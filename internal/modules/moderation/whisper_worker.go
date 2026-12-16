package moderation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/execution/durable"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// WhisperReviewRoute 固定树洞工作映射，不与旧业务队列混用。
func WhisperReviewRoute() durable.Route {
	return durable.Route{Kind: "whisper_review", TargetKind: "moderation_task", EventType: "whisper.review.requested"}
}

// WhisperReviewSink 将技术唤醒和审核任务一起暂存，不在业务事务内发送消息。
type WhisperReviewSink struct{ Logger *zap.Logger }

// Append 实现树洞送审边界；稳定操作标识绑定任务而非发送次数。
func (s WhisperReviewSink) Append(ctx context.Context, db *gorm.DB, in whisper.ReviewSubmission) error {
	if !whisperKind(in.Kind) || in.Round < 1 {
		return command.ErrInvalid
	}
	return durable.Append(
		ctx,
		db,
		s.Logger,
		WhisperReviewRoute(),
		durable.Draft{
			WorkID:           uuid.NewString(),
			OperationID:      in.TaskID,
			EventID:          uuid.NewString(),
			AggregateID:      in.TaskID,
			AggregateVersion: in.ContentVersion,
		},
	)
}

// WhisperAssessment 的 Body/Identity 仅用于公开内容；私密胶囊分类不得返回替换正文。
type WhisperAssessment struct {
	NicknameProof                         *nicknameProof `json:",omitempty"`
	Title                                 string
	Body                                  string
	ProfileNickname                       string `json:",omitempty"`
	Identity                              whisper.IdentityInput
	SchoolRelated, OrdinaryHit, CrisisHit bool
	DetectorVersion                       string
	WordlistEvidence                      *WordlistEvidence `json:",omitempty"`
	wordlistEvaluation                    *WordlistEvaluation
}

// WhisperPublicAnalyzer 明确接受树洞种类和显式身份输入，不能借用旧业务标签推断身份。
type WhisperPublicAnalyzer interface {
	AnalyzeWhisper(context.Context, string, string, whisper.IdentityInput) (WhisperAssessment, error)
}

// WhisperPrivateAnalyzer 只分类胶囊原文，没有公开脱敏返回通道。
type WhisperPrivateAnalyzer interface {
	ClassifyWhisperCapsule(context.Context, string) (MessageAssessment, error)
}

// WhisperWorker 使用持久消费收据、事务外分析和锁内资格复核；不拥有连接池生命周期。
type WhisperWorker struct {
	candidates candidateCursor
	db         *gorm.DB
	logger     *zap.Logger
	codec      *securedata.Codec
	public     WhisperPublicAnalyzer
	private    WhisperPrivateAnalyzer
	cfg        WorkerConfig
	wordlists  wordlistCache
}

// NewWhisperWorker 要求两个不同的分析边界均显式注入；未配置审核时不能启动真实消费者。
func NewWhisperWorker(db *gorm.DB, logger *zap.Logger, codec *securedata.Codec, public WhisperPublicAnalyzer, private WhisperPrivateAnalyzer, cfg WorkerConfig) (*WhisperWorker, error) {
	if db == nil || logger == nil || codec == nil || public == nil || private == nil || cfg.AnalysisTimeout <= 0 ||
		!validateCare(cfg.Care) {
		return nil, durable.ErrInvalid
	}
	if cfg.Care != nil {
		copy := *cfg.Care
		cfg.Care = &copy
	}
	w := &WhisperWorker{db: db, logger: logger, codec: codec, public: public, private: private, cfg: cfg}
	_, e := w.consumer(nil, nil, nil)
	return w, e
}

// Consume 先验证持久事件，再在事务外调用分析器；重复、取消及迟到事件不重建内容。
func (w *WhisperWorker) Consume(ctx context.Context, event durable.Event) (out durable.Consumption, err error) {
	start := time.Now()
	defer func() {
		if recover() != nil {
			err = durable.ErrConfiguration
		}
		w.logger.Info(
			"树洞审核消费完成",
			zap.Bool("applied", out.Applied),
			zap.Bool("replayed", out.Replayed),
			zap.Bool("success", err == nil),
			zap.Duration("duration", time.Since(start)),
		)
	}()
	ctx, cancel := context.WithTimeout(ctx, 2*w.cfg.Consumer.Timeout+w.cfg.AnalysisTimeout)
	defer cancel()
	var r whisperSource
	var rules rules
	var body string
	var title string
	var topics contentquery.VersionTopics
	var snapshot whisper.CommentIdentitySnapshot
	valid, input := false, false
	var deferVersion int64
	prep := w.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var n int64
		e := db.Raw(
			`SELECT count(*) FROM public.outbox_events e JOIN public.work_items w ON w.id=e.work_id WHERE e.event_id=? AND e.event_type=? AND e.aggregate_id=? AND e.aggregate_version=? AND e.work_id=? AND e.created_at=? AND e.superseded_at IS NULL AND w.kind=? AND w.target_id=e.aggregate_id`,
			event.EventID,
			event.EventType,
			event.AggregateID,
			event.AggregateVersion,
			event.CorrelationID,
			event.CreatedAt,
			WhisperReviewRoute().Kind,
		).Scan(&n).Error
		if e != nil || n != 1 || event.EventType != WhisperReviewRoute().EventType {
			return e
		}
		valid = true
		var work entity.WorkItem
		if e = db.Where("id=?", event.CorrelationID).Take(&work).Error; e != nil {
			return e
		}
		var now time.Time
		if e = db.Raw("SELECT clock_timestamp()").Scan(&now).Error; e != nil {
			return e
		}
		if work.Status == "completed" || work.Status == "cancelled" || work.Status == "attention" || work.NextAt.After(now) ||
			work.Status == "leased" && work.LeaseUntil != nil && work.LeaseUntil.After(now) {
			return nil
		}
		r, e = loadWhisper(ctx, db, event.AggregateID)
		if errors.Is(e, command.ErrNotFound) {
			return nil
		}
		if e != nil {
			return e
		}
		ok, e := whisperEligible(ctx, db, r)
		if e != nil || !ok || r.task.Status != "pending" {
			return e
		}
		if r.registry.Kind == "whisper_post" {
			state, e := whisper.ReviewImageState(ctx, db, r.ID, r.ContentVersion)
			if e != nil {
				return e
			}
			if state == "pending" {
				deferVersion = work.Version
				return nil
			}
		}
		rules, e = readCachedRules(db, &w.wordlists)
		if e != nil {
			return e
		}
		body, snapshot, e = whisperDecrypt(ctx, db, w.codec, r)
		if e == nil && r.registry.Kind == "whisper_post" {
			title, e = whisperTitle(ctx, db, w.codec, r)
			if e == nil {
				topics, e = contentquery.ReadVersionTopics(ctx, db, w.codec, r.registry.Kind, r.ID, r.ContentVersion)
			}
		}
		input = e == nil
		return e
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if !valid {
		if prep != nil {
			return out, durable.ErrUnavailable
		}
		return durable.Consumption{Missing: true}, nil
	}
	if prep == nil && deferVersion > 0 {
		return deferForImageReview(ctx, w.db, event.CorrelationID, deferVersion)
	}
	var a *WhisperAssessment
	var scan *entity.ModerationScan
	if prep == nil && input {
		identity := snapshot.IdentityInput
		analysis, stop := context.WithTimeout(ctx, w.cfg.AnalysisTimeout)
		result, e := func() (v WhisperAssessment, e error) {
			defer func() {
				if recover() != nil {
					e = durable.ErrConfiguration
				}
			}()
			matcher, err := w.wordlists.compile(rules)
			if err != nil {
				return v, err
			}
			rules.matcher = matcher
			evidence := rules.evidence()
			result, e := w.analyze(analysis, r, rules, body, identity)
			// 署名只由对此次昵称快照的独立分析产生。
			result.ProfileNickname = ""
			evidence.add("body", result.wordlistEvaluation)
			result.WordlistEvidence = evidence
			if e == nil && title != "" {
				extra, failure := w.analyze(analysis, r, rules, title, identity)
				if failure != nil {
					return result, failure
				}
				if !text(extra.Body, 40) {
					return result, command.ErrUnavailable
				}
				result.Title = extra.Body
				evidence.add("title", extra.wordlistEvaluation)
				result.CrisisHit = result.CrisisHit || extra.CrisisHit
				result.OrdinaryHit = result.OrdinaryHit || extra.OrdinaryHit
				result.SchoolRelated = result.SchoolRelated || extra.SchoolRelated
			}
			if e == nil && r.registry.Kind == "whisper_comment" && identity.Mode == "semi" && snapshot.ProfileNickname != "" {
				extra, failure := w.analyze(analysis, r, rules, snapshot.ProfileNickname, identity)
				if failure != nil {
					return result, failure
				}
				result.ProfileNickname = extra.Body
				evidence.add("nickname", extra.wordlistEvaluation)
				result.CrisisHit = result.CrisisHit || extra.CrisisHit
				result.OrdinaryHit = result.OrdinaryHit || extra.OrdinaryHit
				result.SchoolRelated = result.SchoolRelated || extra.SchoolRelated
			}
			if e != nil {
				return result, e
			}
			result.NicknameProof = nil
			if r.registry.Kind == "whisper_comment" {
				result.Identity = identity
				result.NicknameProof, result.ProfileNickname, e = checkNickname(r.task, snapshot.ProfileNickname, result.ProfileNickname)
				if e != nil {
					// 不得因处理结果无效而抹去原始命中、跳过隔离或默认通过。
					result.OrdinaryHit = true
				}
			}
			school, ordinary, crisis, err := evidence.scanTopics(rules, topics)
			evidence.WeChatManualReview = r.task.WeChatManualReview
			result.SchoolRelated = result.SchoolRelated || school
			result.OrdinaryHit = result.OrdinaryHit || ordinary || r.task.WeChatManualReview
			result.CrisisHit = result.CrisisHit || crisis
			return result, err
		}()
		if e == nil {
			e = analysis.Err()
		}
		stop()
		if e != nil {
			prep = durable.ErrTemporary
		} else if !text(result.DetectorVersion, 80) ||
			r.registry.Kind != "whisper_capsule" &&
				(!text(result.Body, 500) || !whisperIdentitySubset(result.Identity, identity) ||
					r.registry.Kind == "whisper_nickname" && (!text(result.Body, 20) || utf8.RuneCountInString(result.Body) < 2)) {
			prep = durable.ErrConfiguration
		} else {

			raw, _, e := encryptEvidence(ctx, w.codec, "whisper_moderation_projection", r.task.ID, result)
			if e != nil {
				prep = durable.ErrTemporary
			} else {
				a = &result
				scan = &entity.ModerationScan{
					TaskID:           r.task.ID,
					CrisisVersion:    rules.crisis.ID,
					SchoolVersion:    rules.school.ID,
					OrdinaryVersion:  rules.ordinary.ID,
					DetectorVersion:  result.DetectorVersion,
					SchoolRelated:    result.SchoolRelated,
					OrdinaryHit:      result.OrdinaryHit,
					CrisisHit:        result.CrisisHit,
					ProjectionCipher: raw,
				}
			}
		}
	}
	c, e := w.consumer(scan, a, prep)
	if e != nil {
		return out, e
	}
	return c.Consume(ctx, event)
}

func whisperIdentitySubset(candidate, input whisper.IdentityInput) bool {
	if candidate.Mode != input.Mode {
		return false
	}
	// 公开投影只能保留用户输入或将标签全部去除，不能增加或变换标签。
	if candidate.Tags != nil && (input.Tags == nil || *candidate.Tags != *input.Tags) {
		return false
	}
	if (candidate.NicknameVersion == nil) != (input.NicknameVersion == nil) {
		return false
	}
	return candidate.NicknameVersion == nil || *candidate.NicknameVersion == *input.NicknameVersion
}

func (w *WhisperWorker) consumer(scan *entity.ModerationScan, a *WhisperAssessment, prepare error) (*durable.Consumer, error) {
	return durable.NewConsumer(w.db, w.logger, durable.ConsumerDefinition{ConsumerKind: "whisper_review.scan", Route: WhisperReviewRoute(), Discover: func(ctx context.Context, db *gorm.DB, work durable.Work) (command.Discovery, error) {
		return whisperPlan(ctx, db, work.TargetID)
	}, Apply: func(ctx context.Context, tx *command.Tx, work durable.Work) (durable.Decision, error) {
		db := tx.DB().WithContext(ctx)
		r, e := loadWhisper(ctx, db, work.TargetID)
		if errors.Is(e, command.ErrNotFound) {
			return durable.Obsolete, nil
		}
		if e != nil {
			return "", e
		}
		ok, e := whisperEligible(ctx, db, r)
		if e != nil {
			return "", e
		}
		if !ok || r.task.Status != "pending" || r.ContentVersion != work.TargetVersion {
			if r.task.Status == "pending" {
				if e = db.Model(&entity.ModerationTask{}).Where("id=?", r.task.ID).
					Updates(map[string]any{"status": "obsolete", "version": gorm.Expr("version+1")}).
					Error; e != nil {
					return "", e
				}
			}
			return durable.Obsolete, nil
		}
		if prepare != nil {
			return "", prepare
		}
		if scan == nil || a == nil {
			return "", durable.ErrConfiguration
		}
		if e = db.Create(scan).Error; e != nil {
			return "", e
		}
		if e = db.Model(&entity.ContentRegistry{}).Where("id=?", r.registry.ID).Updates(map[string]any{
			"school_related":           a.SchoolRelated,
			"school_detection_state":   "completed",
			"school_detection_version": a.DetectorVersion + "/" + scan.SchoolVersion,
		}).Error; e != nil {
			return "", e
		}
		state := "pending"
		taskState := "human_required"
		var decision any
		var reason, revision any
		mediaState := "approved"
		if r.registry.Kind == "whisper_post" {
			mediaState, e = whisper.ReviewImageState(ctx, db, r.ID, r.ContentVersion)
			if e != nil {
				return "", e
			}
			if mediaState == "pending" {
				return "", durable.ErrTemporary
			}
		}
		if a.CrisisHit {
			if _, e = captureWhisperCrisis(ctx, db, w.codec, r, tx.Now(), a.WordlistEvidence); e != nil {
				return "", e
			}
		} else if mediaState != "approved" {
			state, taskState, decision = "rejected", "rejected", "rejected"
			reason = "有图片未通过安全检测"
			if mediaState == "expired" {
				reason = "有图片未能在检测时限内确认"
			}
			revision = "请移除或重新上传有问题的图片后再提交"
		} else if !a.SchoolRelated && !a.OrdinaryHit && !r.task.WeChatManualReview {
			state = "approved"
			taskState = "approved"
			decision = "approved"
		}
		if e = applyWhisperReview(ctx, db, w.codec, r, *a, state, false, tx.Now()); e != nil {
			return "", e
		}
		e = db.Model(&entity.ModerationTask{}).Where("id=?", r.task.ID).
			Updates(map[string]any{"status": taskState, "decision": decision, "reason": reason, "revision_suggestion": revision, "version": gorm.Expr("version+1")}).
			Error
		return durable.Complete, e
	}}, w.cfg.Consumer)
}

// ProcessNext 从数据库补偿未完成的树洞工作，不依赖消息唤醒持续存在。
func (w *WhisperWorker) ProcessNext(ctx context.Context) (out durable.Consumption, err error) {
	ctx, cancel := context.WithTimeout(ctx, w.cfg.Consumer.Timeout)
	defer cancel()
	var events []durable.Event
	err = w.db.WithContext(ctx).Raw(`SELECT e.event_id,e.event_type,e.aggregate_id,e.aggregate_version,e.work_id AS correlation_id,e.created_at FROM public.work_items w JOIN public.outbox_events e ON e.work_id=w.id AND e.superseded_at IS NULL WHERE w.kind=? AND w.status IN ('pending','retry_wait','leased') AND w.next_at<=clock_timestamp() AND (w.status<>'leased' OR w.lease_until<=clock_timestamp()) ORDER BY w.next_at,w.id LIMIT 1`, WhisperReviewRoute().
		Kind).
		Scan(&events).
		Error
	if err != nil {
		return out, durable.ErrUnavailable
	}
	if len(events) == 0 {
		return durable.Consumption{Deferred: true}, nil
	}
	return w.Consume(ctx, events[0])
}

// ProcessCrisisDelivery 复用持久租约投递，仅需要显式站内关怀资料，不提供外部通知。
func (w *WhisperWorker) ProcessCrisisDelivery(ctx context.Context) (bool, error) {
	return (&Worker{db: w.db, logger: w.logger, codec: w.codec, cfg: w.cfg, whispersOnly: true}).ProcessCrisisDelivery(ctx)
}

// applyWhisperReview 仅消费已审核候选；胶囊只改变审核状态，不改写原文或提前解锁。
func applyWhisperReview(ctx context.Context, db *gorm.DB, codec *securedata.Codec, r whisperSource, a WhisperAssessment, state string, humanApproved bool, now time.Time) error {
	if state == "approved" && r.registry.Kind == "whisper_post" {
		if err := whisper.VerifyReviewImages(ctx, db, r.ID, r.ContentVersion); err != nil {
			return err
		}
	}

	if e := db.Model(&entity.ContentRegistry{}).Where("id=?", r.registry.ID).
		Update("status", map[string]string{"pending": "human_required", "approved": "approved", "rejected": "rejected"}[state]).
		Error; e != nil {
		return e
	}
	switch r.registry.Kind {
	case "whisper_nickname":
		u := map[string]any{"review_state": state, "control_version": gorm.Expr("control_version+1")}
		if state == "approved" {
			u["public_label"] = a.Body
			u["revoked_at"] = nil
		} else {
			u["public_label"] = nil
		}
		if e := db.Model(&entity.WhisperNicknameVersion{}).Where("content_registry_id=?", r.ID).Updates(u).Error; e != nil {
			return e
		}
		if state == "approved" {
			return db.Model(&entity.WhisperPreference{}).Where(
				"account_id=? AND candidate_nickname_version=?",
				r.OwnerID,
				r.ContentVersion,
			).Updates(map[string]any{
				"active_nickname_version":    r.ContentVersion,
				"candidate_nickname_version": nil,
				"version":                    gorm.Expr("version+1"),
			}).Error
		}
		return nil
	case "whisper_capsule":
		if e := db.Model(&entity.WhisperCapsule{}).Where("id=?", r.ID).
			Updates(map[string]any{"review_state": state, "version": gorm.Expr("version+1")}).
			Error; e != nil {
			return e
		}
		if state == "approved" {
			return whisper.ResumeCapsuleUnlock(ctx, db, r.ID)
		}
		return nil
	}
	identity := whisper.PublicIdentity{
		Mode:     r.IdentityMode,
		Label:    "",
		Tags:     a.Identity.Tags,
		IsAuthor: r.registry.Kind == "whisper_post",
	}
	if identity.Mode == "semi" && r.registry.Kind == "whisper_comment" && text(a.ProfileNickname, 40) {
		identity.Label = a.ProfileNickname
	} else if identity.Mode == "named" {
		var n entity.WhisperNicknameVersion
		if e := db.Select("public_label").Where("account_id=? AND nickname_version=?", r.OwnerID, *r.NicknameVersion).Take(&n).Error; e != nil {
			return e
		}
		if n.PublicLabel == nil {
			return command.ErrConflict
		}
		identity.Label = *n.PublicLabel
	}
	raw, _ := json.Marshal(identity)
	codes := []string{}
	if a.SchoolRelated && !humanApproved {
		codes = append(codes, "UNVERIFIED_SCHOOL")
	}
	notice, _ := json.Marshal(codes)
	u := map[string]any{
		"review_state":    state,
		"school_related":  a.SchoolRelated,
		"public_body":     nil,
		"public_identity": nil,
		"notice_codes":    json.RawMessage(notice),
	}
	if state == "approved" {
		u["public_body"] = a.Body
		u["public_identity"] = json.RawMessage(raw)
	}
	if r.registry.Kind == "whisper_post" {
		u["public_title"] = nil
		if state == "approved" {
			if a.Title == "" {
				a.Title = "未命名悄悄话"
			}
			u["public_title"] = a.Title
			maps.Copy(u, contentquery.PublicTopicValues(a.WordlistEvidence.reviewedTopics()))
		}
	}
	var model any = &entity.WhisperPostVersion{}
	var resource any = &entity.WhisperPost{}
	if r.registry.Kind == "whisper_comment" {
		model = &entity.WhisperCommentVersion{}
		resource = &entity.WhisperComment{}
	}
	if e := db.Model(model).Where("content_registry_id=?", r.registry.ID).Updates(u).Error; e != nil {
		return e
	}
	updates := map[string]any{"review_state": state, "version": gorm.Expr("version+1"), "updated_at": now}
	if state == "approved" {
		updates["published_at"] = now
		if r.registry.Kind == "whisper_post" {
			updates["first_published_at"] = gorm.Expr("COALESCE(first_published_at, ?)", now)
			updates["published_content_version"] = r.ContentVersion
		}
	}
	if e := db.Model(resource).Where("id=?", r.ID).Updates(updates).Error; e != nil {
		return e
	}
	if r.registry.Kind == "whisper_comment" && state == "rejected" {
		return contentquery.NotifyRejectedComment(db, "whisper", r.OwnerID, r.ID, r.ContentVersion)
	}
	if r.registry.Kind == "whisper_comment" && state == "approved" {
		return whisper.AppendCommentNotice(ctx, db, r.ID, now)
	}
	return nil
}

// Maintain 由宿主在审核补偿之外独立驱动危机投递，停止时与消费一起等待退出。
func (w *WhisperWorker) Maintain(ctx context.Context) error {
	if _, e := w.ProcessCrisisDelivery(ctx); e != nil {
		return e
	}
	return w.backfillCandidate(ctx)
}
