package moderation

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/execution/durable"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// TaskBoxScreening 在内容进程内完成任务盒自动通过、人工待审和危机隔离分流。
type TaskBoxScreening struct {
	cache  *boxRuleCache
	Retry  durable.ConsumerConfig
	Pauses command.TaskBoxPauses
	DB     *gorm.DB
	Codec  *securedata.Codec
}

// BoxCandidates 是扫描与只读积压统计共用的有效候选范围。
const BoxCandidates = `FROM public.task_box_entries b
 JOIN public.accounts a ON a.id=b.author_id AND a.lifecycle='active'
 JOIN public.wishes w ON w.id=b.wish_id AND w.state='published' AND w.draft_deleted_at IS NULL
 JOIN public.accounts owner_account ON owner_account.id=w.owner_id AND owner_account.lifecycle='active'
 WHERE b.status='pending' AND b.type IN ('task','reply','feedback','report')
 AND (b.parent_id IS NULL OR EXISTS (SELECT 1 FROM public.task_box_entries p WHERE p.id=b.parent_id
 AND p.revision=b.parent_version AND p.status='approved'))
 AND (b.screening='queued' OR (b.screening='isolated' AND EXISTS (
 SELECT 1 FROM evidence.crisis_cases c WHERE c.content_type='task_box_'||b.type
 AND c.source_entity_id=b.id AND c.source_content_version=b.revision AND c.status IN ('resolved','false_positive'))))
`

// ProcessNext 锁定单个待审版本。隔离、证据和关怀同时提交，误报只退回人工审核。
func (w TaskBoxScreening) ProcessNext(ctx context.Context) (out durable.Consumption, err error) {
	out, err = w.process(ctx)
	if !errors.Is(err, errColdRules) {
		return out, err
	}
	// 首次事务回滚释放行锁后才装载。发布竞争时仅再尝试一次。
	if e := w.loadMatcher(ctx); e != nil {
		return durable.Consumption{}, e
	}
	out, err = w.process(ctx)
	if errors.Is(err, errColdRules) {
		return durable.Consumption{Deferred: true}, nil
	}
	return out, err
}

func (w TaskBoxScreening) process(ctx context.Context) (out durable.Consumption, err error) {
	var failed *entity.TaskBoxEntry
	var locked time.Time
	err = w.DB.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var row entity.TaskBoxEntry
		if e := db.Raw(`SELECT b.* ` + BoxCandidates + ` AND NOT b.screen_attention AND (b.screen_next_at IS NULL OR b.screen_next_at<=statement_timestamp()) ORDER BY b.created_at,b.id LIMIT 1 FOR UPDATE OF b SKIP LOCKED`).Scan(&row).Error; e != nil {
			return e
		}
		if row.ID == "" {
			out.Missing = true
			return nil
		}
		if w.cache != nil {
			locked = time.Now()
		}
		route := boxManual
		update := map[string]any{"screening": "clear", "screen_attempts": 0, "screen_attention": false, "screen_next_at": nil}
		if row.Screening == "isolated" {
			var c entity.EvidenceCrisisCase
			if e := db.Where("content_type=? AND source_entity_id=? AND source_content_version=?", "task_box_"+row.Type, row.ID, row.Revision).Take(&c).Error; e != nil {
				return e
			}
			if c.Status == "resolved" {
				update["status"] = "rejected"
				update["screening"] = "isolated"
				update["version"] = row.Version + 1
			} else if c.Status != "false_positive" {
				return command.ErrConflict
			}
		} else {
			var e error
			route, e = w.screen(ctx, db, row)
			if errors.Is(e, errBoxPayload) {
				failed = &row
			}
			if e != nil {
				return e
			}
			if route == boxCrisis {
				update["screening"] = "isolated"
			}
		}
		if e := db.Model(&row).Updates(update).Error; e != nil {
			return e
		}
		if route == boxAutomatic {
			if e := wish.AutoApproveBoxEntry(command.WithTaskBoxPauses(ctx, w.Pauses), db, row); e != nil {
				return e
			}
		}
		out.Applied = true
		return nil
	})
	if !locked.IsZero() {
		w.cache.log.Debug("任务盒领取完成", zap.String("event", "box_rules_lock"), zap.Duration("held", time.Since(locked)), zap.Bool("reload", errors.Is(err, errColdRules)), zap.Bool("applied", err == nil && out.Applied))
	}
	if failed != nil && errors.Is(err, errBoxPayload) {
		if e := w.retryPayload(ctx, *failed); e != nil {
			return durable.Consumption{}, e
		}
		return durable.Consumption{}, command.ErrUnavailable
	}
	if err != nil {
		return durable.Consumption{}, err
	}
	return out, nil
}

var errBoxPayload = errors.New("任务盒正文格式无效")

// 首次事务回滚后按原尝试代次有条件地登记。并发改稿、成功分流或另一进程已登记时放弃旧结果。
func (w TaskBoxScreening) retryPayload(ctx context.Context, row entity.TaskBoxEntry) error {
	limit, delay, timeout := w.Retry.MaxAttempts, w.Retry.RetryDelay, w.Retry.Timeout
	if limit <= 0 {
		limit = 3
	}
	if delay <= 0 {
		delay = time.Minute
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	update := map[string]any{"screen_attempts": row.ScreenAttempts + 1, "screen_attention": row.ScreenAttempts+1 >= limit, "screen_next_at": nil}
	if row.ScreenAttempts+1 < limit {
		update["screen_next_at"] = gorm.Expr("clock_timestamp()+? * interval '1 microsecond'", delay.Microseconds())
	}
	return w.DB.WithContext(ctx).Model(&entity.TaskBoxEntry{}).
		Where("id=? AND revision=? AND version=? AND screen_attempts=?", row.ID, row.Revision, row.Version, row.ScreenAttempts).
		Where("status='pending' AND screening='queued' AND NOT screen_attention").Updates(update).Error
}

type boxReviewRoute int

const (
	boxManual boxReviewRoute = iota
	boxAutomatic
	boxCrisis
)

// boxRoute 只依据生效的审核规则分流，提示词不触发人工。危机隔离优先于微信复核和举报。
func boxRoute(kind string, manual *bool, body, label WordlistEvaluation) boxReviewRoute {
	if body.routesTo("crisis") || label.routesTo("crisis") {
		return boxCrisis
	}
	if manual == nil || *manual || len(body.Routes) != 0 || len(label.Routes) != 0 {
		return boxManual
	}
	switch kind {
	case "task", "reply", "feedback":
		return boxAutomatic
	default:
		return boxManual
	}
}

func (w TaskBoxScreening) screen(ctx context.Context, db *gorm.DB, row entity.TaskBoxEntry) (boxReviewRoute, error) {
	var env securedata.Envelope
	if json.Unmarshal(row.Payload, &env) != nil {
		return boxManual, errBoxPayload
	}
	cleartext, err := w.Codec.Decrypt(ctx, securedata.Binding{Purpose: "task_box_" + row.Type, ObjectID: row.ID, Version: uint64(row.Revision)}, env)
	if errors.Is(err, securedata.ErrInvalidEnvelope) {
		return boxManual, errBoxPayload
	}
	if err != nil {
		return boxManual, err
	}
	defer clear(cleartext)
	var content struct {
		Body, Label        string
		WeChatManualReview *bool
	}
	if json.Unmarshal(cleartext, &content) != nil || content.Body == "" {
		return boxManual, errBoxPayload
	}
	snapshot, matcher, err := w.boxRules(db)
	if err != nil {
		return boxManual, err
	}
	evaluation := matcher.scan(content.Body)
	identity := matcher.scan(content.Label)
	route := boxRoute(row.Type, content.WeChatManualReview, evaluation, identity)
	if route != boxCrisis {
		return route, nil
	}
	proof := snapshot.evidence()
	proof.add("body", &evaluation)
	proof.add("identity", &identity)
	return boxCrisis, w.isolate(ctx, db, row, content.Body, proof)
}

// 证据不引用普通评论或其他人的任务。学号仅从该作者当前的受控身份记录解密。
func (w TaskBoxScreening) isolate(ctx context.Context, db *gorm.DB, row entity.TaskBoxEntry, body string, proof *WordlistEvidence) error {
	subject := crisisSubject{AccountID: row.AuthorID, WordlistEvidence: proof}
	identityStatus := "not_verified"
	var secret entity.IdentitySecret
	err := db.Where("account_id=? AND purpose='student_number'", row.AuthorID).Take(&secret).Error
	if err == nil {
		var env securedata.Envelope
		if json.Unmarshal(secret.Envelope, &env) != nil {
			return command.ErrUnavailable
		}
		data, e := w.Codec.Decrypt(ctx, securedata.Binding{Purpose: "student_number", ObjectID: row.AuthorID, Version: uint64(secret.ContentVersion)}, env)
		if e != nil {
			return e
		}
		subject.StudentNumber = string(data)
		clear(data)
		identityStatus = "verified"
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	scope, id, item := uuid.NewString(), uuid.NewString(), uuid.NewString()
	cipher, key, err := encryptEvidence(ctx, w.Codec, "crisis_body", item, body)
	if err != nil {
		return err
	}
	owner, _, err := encryptEvidence(ctx, w.Codec, "crisis_subject", item, subject)
	if err != nil {
		return err
	}
	var now time.Time
	if err = db.Raw("SELECT clock_timestamp()").Scan(&now).Error; err != nil {
		return err
	}
	handoff := HandoffAt(now)
	for _, record := range []any{
		&entity.EvidenceCase{ID: scope, Kind: "crisis", SourceRef: uuid.NewString(), Status: "open", CreatedAt: now},
		&entity.EvidenceCrisisCase{ID: id, EvidenceCaseID: scope, ContentType: "task_box_" + row.Type, Status: "pending_handling",
			DetectedAt: now, Version: 1, HandoffAt: &handoff, IdentityStatus: &identityStatus, SourceEntityID: &row.ID, SourceContentVersion: &row.Revision},
		&entity.EvidenceItem{ID: item, CaseID: scope, SubjectCipher: owner, BodyCipher: cipher, KeyRef: key, CreatedAt: now},
		&entity.CrisisDelivery{ID: uuid.NewString(), CaseID: id, Kind: "care", Status: "pending", NextAt: now},
	} {
		if err = db.Create(record).Error; err != nil {
			return err
		}
	}
	return nil
}
