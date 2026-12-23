package privacy

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// cleanGraph 只在已注销主体锁下发现普通清理边界，不把完整对端账号纳入删除集合。
type cleanGraph struct {
	wishComments, boxEntries                                   []string
	matchmakingEnrollments, matchmakingPairs, matchmakingTasks []string
	posts, comments, capsules, nicknames, relatedComments      []string
	wishes, applications, matches, conversations, messages     []string
	contents, tasks, assets, notifications, works, refs        []string
}

func collect(db *gorm.DB, id string) (g cleanGraph, err error) {
	queries := []struct {
		dst *[]string
		sql string
	}{
		{&g.boxEntries, taskBoxAffected + "SELECT id FROM affected"},
		{&g.wishes, `SELECT id FROM public.wishes WHERE owner_id=?`},
		{&g.wishComments, `SELECT id FROM public.wish_comments WHERE author_id=? OR wish_id IN(SELECT id FROM public.wishes WHERE owner_id=?)`},
		{
			&g.applications,
			`SELECT id FROM public.applications WHERE applicant_id=? OR wish_id IN (SELECT id FROM public.wishes WHERE owner_id=?)`,
		},
		{&g.matches, `SELECT id FROM public.matches WHERE requester_id=? OR helper_id=?`},
		{
			&g.conversations,
			`SELECT id FROM public.conversations
WHERE match_id IN (SELECT id FROM public.matches WHERE requester_id=? OR helper_id=?)
OR matchmaking_pair_id IN (SELECT pair_id FROM public.matchmaking_members WHERE account_id=?)`,
		},
		{&g.assets, `SELECT id FROM public.assets WHERE owner_id=?`},
	}
	for _, q := range queries {
		var args []any
		for _, c := range q.sql {
			if c == '?' {
				args = append(args, id)
			}
		}
		if err = db.Raw(q.sql, args...).Scan(q.dst).Error; err != nil {
			return
		}
	}
	if err = db.Model(&entity.Message{}).Where("sender_id=? OR conversation_id IN ?", id, g.conversations).
		Pluck("id", &g.messages).Error; err != nil {
		return
	}
	if err = collectMatchmaking(db, id, &g); err != nil {
		return
	}
	if err = collectWhispers(db, id, &g); err != nil {
		return
	}
	if err = db.Model(&entity.ContentRegistry{}).Where(
		"author_id=? OR entity_id IN ? OR entity_id IN ? OR entity_id IN ? OR entity_id IN ?",
		id,
		g.wishes,
		g.wishComments,
		g.applications,
		g.messages,
	).Pluck("id", &g.contents).Error; err != nil {
		return
	}
	if err = db.Model(&entity.ModerationTask{}).Where("content_id IN ?", g.contents).Pluck("id", &g.tasks).Error; err != nil {
		return
	}
	g.refs = append(g.refs, id)
	g.refs = append(g.refs, g.boxEntries...)
	guideRefs, err := collectGuideRefs(db, id)
	if err != nil {
		return g, err
	}
	g.refs = append(g.refs, guideRefs...)
	for _, ids := range [][]string{
		g.matchmakingEnrollments,
		g.matchmakingPairs,
		g.matchmakingTasks,
		g.wishes,
		g.wishComments,
		g.applications,
		g.matches,
		g.conversations,
		g.messages,
		g.contents,
		g.tasks,
		g.assets,
		g.posts,
		g.comments,
		g.capsules,
		g.nicknames,
	} {
		g.refs = append(g.refs, ids...)
	}
	for _, q := range []struct {
		model any
		where string
	}{

		{&entity.IdentityReview{}, "account_id=?"},
		{&entity.Feedback{}, "account_id=?"},
		{&entity.CollectionSubmission{}, "account_id=?"},
		{&entity.LearningApplication{}, "applicant_id=?"},
		{&entity.LearningOfferingComment{}, "author_id=?"},
		{&entity.LearningCourseComment{}, "author_id=?"},
		{&entity.Penalty{}, "account_id=?"},
		{&entity.Appeal{}, "account_id=?"},
		{&entity.Report{}, "reporter_id=?"},
	} {
		var ids []string
		if err = db.Model(q.model).Where(q.where, id).Pluck("id", &ids).Error; err != nil {
			return
		}
		g.refs = append(g.refs, ids...)
	}
	var reportIDs []string
	if err = db.Model(&entity.Report{}).Where("reporter_id=? OR content_id IN ? OR target_id IN ?", id, g.contents, g.refs).
		Pluck("id", &reportIDs).
		Error; err != nil {
		return
	}
	g.refs = append(g.refs, reportIDs...)
	if err = db.Model(&entity.CareCard{}).Where("recipient_id=?", id).Pluck("id", &g.notifications).Error; err != nil {
		return
	}
	g.refs = append(g.refs, g.notifications...)
	if err = db.Model(&entity.Notification{}).Where(
		"recipient_id=? OR target_ref IN ? OR id IN (SELECT notification_id FROM public.whisper_notification_refs WHERE source_id IN ? OR target_id IN ? OR comment_id IN ?)",
		id,
		g.refs,
		g.refs,
		g.refs,
		g.refs,
	).Pluck("id", &g.notifications).Error; err != nil {
		return
	}
	g.refs = append(g.refs, g.notifications...)
	if err = db.Model(&entity.WorkItem{}).Where("target_id IN ?", g.refs).Pluck("id", &g.works).Error; err != nil {
		return
	}
	g.refs = append(g.refs, g.works...)
	return
}

func deleteRows(db *gorm.DB, model any, query string, args ...any) error {
	return db.Where(query, args...).Delete(model).Error
}

// cleanAccount 按外键顺序删除普通聊天双方、版本、审计及身份占用。证据域不在此权限边界。
func cleanAccount(db *gorm.DB, id string) error {
	g, e := collect(db, id)
	if e != nil {
		return e
	}
	if e = db.Model(&entity.WhisperComment{}).Where("author_id<>? AND post_id IN ?", id, g.posts).Update("post_id", nil).Error; e != nil {
		return e
	}
	// 保留对端仍有效处罚，但移除已删普通内容引用；已限定证据不依赖该外键。
	if e = db.Model(&entity.Penalty{}).Where("account_id<>? AND content_id IN ?", id, g.contents).Update("content_id", nil).Error; e != nil {
		return e
	}
	// 关联内容注销会清除其他作者的回执。只保留失效标志与散列，避免后续核实误报未受理。
	if e = db.Exec(`INSERT INTO public.comment_seals(actor_id,command_kind,key_hash,request_hash)
 SELECT r.actor_id,'erased:'||encode(sha256(convert_to(r.command_kind,'UTF8')),'hex'),r.key_hash,r.request_hash
 FROM public.command_receipts r JOIN public.accounts a ON a.id=r.actor_id
 WHERE r.actor_kind='student' AND r.actor_id<>? AND r.result_ref IN ?
 AND (r.command_kind LIKE 'POST /api/v1/wishes/%/comments'
 OR r.command_kind LIKE 'POST /api/v1/guides/%/comments'
 OR r.command_kind LIKE 'POST /api/v1/whispers/posts/%/comments'
 OR r.command_kind LIKE 'PUT /api/v1/me/wish-comments/%'
 OR r.command_kind LIKE 'PUT /api/v1/me/whispers/comments/%')
 ON CONFLICT DO NOTHING`, id, g.refs).Error; e != nil {
		return e
	}
	if e = cleanGuides(db, id); e != nil {
		return e
	}
	steps := []struct {
		model any
		where string
		args  []any
	}{
		{&entity.ContentFavorite{}, "account_id=? OR (target_kind='wish' AND target_id IN ?) OR (target_kind='whisper_post' AND target_id IN ?)", []any{id, g.wishes, g.posts}},
		{&entity.ContentViewEvent{}, "(target_kind='wish' AND target_id IN ?) OR (target_kind='whisper_post' AND target_id IN ?)", []any{g.wishes, g.posts}},
		{&entity.ContentStatistic{}, "(target_kind='wish' AND target_id IN ?) OR (target_kind='whisper_post' AND target_id IN ?)", []any{g.wishes, g.posts}},
		{&entity.ContentCommentNotice{}, "comment_id IN ? OR recipient_id=?", []any{g.wishComments, id}},
		{&entity.TaskBoxEntry{}, "id IN ?", []any{g.boxEntries}},
		{&entity.WishCommentVersion{}, "comment_id IN ?", []any{g.wishComments}},
		{&entity.WishComment{}, "id IN ?", []any{g.wishComments}},
		{&entity.DeliveryAttempt{}, "notification_id IN ?", []any{g.notifications}},
		{&entity.WhisperNotificationRef{}, "notification_id IN ?", []any{g.notifications}},
		{&entity.Notification{}, "id IN ?", []any{g.notifications}},
		{&entity.CareCard{}, "recipient_id=?", []any{id}},
		{&entity.AccessAudit{}, "subject_ref IN ?", []any{g.refs}},
		{&entity.CommunityGuideAction{}, "target_id IN ?", []any{g.refs}},
		{&entity.MatchmakingAudit{}, "actor_id=? OR subject_ref IN ?", []any{id, g.refs}},
		{&entity.MatchmakingOpen{}, "account_id=? OR task_id IN ?", []any{id, g.matchmakingTasks}},
		{&entity.ResourceFeedback{}, "account_id=?", []any{id}},
		{&entity.Feedback{}, "account_id=?", []any{id}},
		{&entity.CollectionSubmission{}, "account_id=?", []any{id}},
		{&entity.ResourceAudit{}, "(operation LIKE 'learning.application.%' OR operation LIKE 'learning.comment.%') AND target_id IN ?", []any{g.refs}},
		{&entity.LearningApplication{}, "applicant_id=?", []any{id}},
		{&entity.LearningOfferingComment{}, "author_id=?", []any{id}},
		{&entity.LearningCourseComment{}, "author_id=?", []any{id}},
		{&entity.LearningStyleIntent{}, "account_id=?", []any{id}},
		{&entity.CommentSeal{}, "actor_id=?", []any{id}},
		{&entity.LearningStyleVote{}, "account_id=?", []any{id}},
		{
			&entity.CommandReceipt{},
			"(actor_kind='student' AND actor_id=?) OR result_ref IN ?",
			[]any{id, g.refs},
		},
		{
			&entity.ConsumerReceipt{},
			"operation_id IN (SELECT operation_id FROM public.work_items WHERE id IN ?)",
			[]any{g.works},
		},
		{&entity.OutboxEvent{}, "work_id IN ? OR aggregate_id IN ?", []any{g.works, g.refs}},
		{&entity.WorkItem{}, "id IN ?", []any{g.works}},
		{
			&entity.Report{},
			"reporter_id=? OR content_id IN ? OR target_id IN ?",
			[]any{id, g.contents, g.refs},
		},
		{
			&entity.Appeal{},
			"account_id=? OR penalty_id IN (SELECT id FROM public.penalties WHERE account_id=?)",
			[]any{id, id},
		},
		{&entity.Penalty{}, "account_id=?", []any{id}},
		{&entity.ContentRestriction{}, "content_id IN ?", []any{g.contents}},
		{&entity.ModerationScan{}, "task_id IN ?", []any{g.tasks}},
		{&entity.Message{}, "id IN ?", []any{g.messages}},
		{&entity.Conversation{}, "id IN ?", []any{g.conversations}},
		{&entity.MatchmakingPair{}, "id IN ?", []any{g.matchmakingPairs}},
		{&entity.MatchmakingEnrollment{}, "id IN ?", []any{g.matchmakingEnrollments}},
		{&entity.Match{}, "id IN ?", []any{g.matches}},
		{&entity.Application{}, "id IN ?", []any{g.applications}},
		{&entity.StoryVersion{}, "wish_id IN ?", []any{g.wishes}},
		{&entity.WishVersion{}, "wish_id IN ?", []any{g.wishes}},
		{&entity.Wish{}, "id IN ?", []any{g.wishes}},
		{&entity.WhisperHug{}, "actor_id=? OR post_id IN ?", []any{id, g.posts}},
		{&entity.WhisperAlias{}, "actor_id=? OR post_id IN ?", []any{id, g.posts}},
		{&entity.WhisperCommentVersion{}, "comment_id IN ?", []any{g.comments}},
		{&entity.WhisperComment{}, "id IN ?", []any{g.comments}},
		{&entity.WhisperPostVersion{}, "post_id IN ?", []any{g.posts}},
		{&entity.WhisperPost{}, "id IN ?", []any{g.posts}},
		{&entity.WhisperCapsule{}, "id IN ?", []any{g.capsules}},
		{&entity.WhisperPreference{}, "account_id=?", []any{id}},
		{&entity.WhisperNicknameVersion{}, "account_id=?", []any{id}},
		{&entity.ModerationTask{}, "id IN ?", []any{g.tasks}},
		{&entity.ContentRegistry{}, "id IN ?", []any{g.contents}},
		{
			&entity.PrivacyHold{},
			"target_id IN ? OR target_id IN ? OR target_id IN ? OR target_id IN ? OR target_id IN ? OR target_id IN ?",
			[]any{g.wishes, g.posts, g.comments, g.capsules, g.nicknames, g.wishComments},
		},
		{&entity.ShareLink{}, "target_id IN ?", []any{g.wishes}},
		{&entity.IdentityReview{}, "account_id=?", []any{id}},
		{&entity.Asset{}, "owner_id=?", []any{id}},
		{&entity.Block{}, "owner_id=? OR target_id=?", []any{id, id}},
		{&entity.Session{}, "account_id=?", []any{id}},
	}
	// 幸存故事先移除所有已删匹配的引用；保留稳定内容屏障，不随普通关系清理。
	if e = db.Model(&entity.StoryVersion{}).Where("source_match_id IN ?", g.matches).
		Updates(map[string]any{"source_match_id": nil, "peer_epoch": nil}).
		Error; e != nil {
		return e
	}
	for _, step := range steps {
		if e = deleteRows(db, step.model, step.where, step.args...); e != nil {
			return e
		}
	}
	// 直传原图已移交独立账本。先移除预约再删账号，不靠外键级联丢弃归属。
	if e = deleteRows(db, &entity.StudentMediaReservation{}, "owner_id=?", id); e != nil {
		return e
	}
	// 所有该主体的清理工作先清空FK，避免账号物理删除留下回执关联。
	if e = db.Model(&entity.DeletionJob{}).Where("subject_ref=?", id).Update("subject_ref", nil).Error; e != nil {
		return e
	}
	// 已安装的头像立即进入外部清理，未完成的上传仍保留其预约期限。
	if e = db.Model(&entity.AccountAvatar{}).Where("owner_id=? AND installed_at IS NOT NULL AND removed_at IS NULL", id).Update("removable_after", gorm.Expr("clock_timestamp()")).Error; e != nil {
		return e
	}
	if e = db.Model(&entity.WishImage{}).Where("owner_id=? AND installed_at IS NOT NULL AND removed_at IS NULL", id).Update("removable_after", gorm.Expr("clock_timestamp()")).Error; e != nil {
		return e
	}
	if e = db.Model(&entity.WhisperImage{}).Where("owner_id=? AND removed_at IS NULL", id).Update("removable_after", gorm.Expr("clock_timestamp()")).Error; e != nil {
		return e
	}
	if err := deleteRows(db, &entity.Account{}, "id=? AND lifecycle='deleting'", id); err != nil {
		return err
	}
	return checkRemovedRefs(db, g.refs)
}

// checkRemovedRefs 在本次清理事务内校验原资源的多态引用，避免删除主体后再也查不到线索。
// 原引用均为数据库 UUID，按一个参数传入，避免大批次耗尽 PostgreSQL 参数数量。
func checkRemovedRefs(db *gorm.DB, refs []string) error {
	var present bool
	err := db.Raw(`WITH removed AS (SELECT unnest(string_to_array(?, ',')::uuid[]) AS id)
        SELECT EXISTS (
            SELECT 1 FROM public.access_audits WHERE subject_ref IN (SELECT id FROM removed)
            UNION ALL SELECT 1 FROM public.notifications WHERE target_ref IN (SELECT id FROM removed)
            UNION ALL SELECT 1 FROM public.command_receipts WHERE result_ref IN (SELECT id FROM removed)
            UNION ALL SELECT 1 FROM public.work_items WHERE target_id IN (SELECT id FROM removed)
            UNION ALL SELECT 1 FROM public.outbox_events WHERE aggregate_id IN (SELECT id FROM removed)
            UNION ALL SELECT 1 FROM public.reports WHERE target_id IN (SELECT id FROM removed)
        )`, strings.Join(refs, ",")).Scan(&present).Error
	if err != nil {
		return err
	}
	if present {
		return command.ErrUnavailable
	}
	return nil
}

func cleanEvidence(db *gorm.DB, id string) error {
	for _, step := range []struct {
		model any
		where string
	}{

		{
			&entity.CrisisDelivery{},
			"case_id IN (SELECT id FROM evidence.crisis_cases WHERE evidence_case_id=?)",
		},

		{&entity.EvidenceItem{}, "case_id=?"},
		{&entity.EvidenceAction{}, "case_id=?"},
		{&entity.EvidenceAsset{}, "case_id=?"},

		{&entity.EvidenceCrisisCase{}, "evidence_case_id=?"},
		{&entity.EvidenceCase{}, "id=?"},
	} {
		if e := deleteRows(db, step.model, step.where, id); e != nil {
			return e
		}
	}
	return nil
}

// Reconcile 从独立日志重建丢失的受理事务。after为空开始扫描，返回空游标时该轮结束。
// 宿主循环推进游标，避免未完成的旧意图阻塞超过一百项的新请求；游标不作为权威持久状态。
func (s *Service) Reconcile(ctx context.Context, after string, limit int, scope string) (next string, err error) {
	defer s.done("intent.reconcile", "", time.Now(), &err)
	if scope != "account" && scope != "evidence" {
		return "", command.ErrInvalid
	}
	rows, e := s.journal.Pending(ctx, after, limit)
	if e != nil {
		return "", e
	}
	for _, in := range rows {
		next = in.ID
		if in.Scope != scope {
			continue
		}
		e = s.reconcileOne(ctx, in, nil)
		if e != nil && err == nil {
			err = e
		}
	}
	if len(rows) < limit {
		next = ""
	}
	return
}

func (s *Service) reconcileOne(ctx context.Context, in Intent, round *string) error {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Command.Timeout)
	defer cancel()
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if in.Scope == "account" {
			if e := db.Exec("SELECT pg_advisory_xact_lock(624109174)").Error; e != nil {
				return e
			}
		}
		var exists int64
		model := any(&entity.Account{})
		if in.Scope == "evidence" {
			model = &entity.EvidenceCase{}
		}
		if e := db.Model(model).Where("id=?", in.Target).Count(&exists).Error; e != nil {
			return e
		}
		var plan command.Discovery
		var e error
		if exists > 0 {
			if in.Scope == "account" {
				plan, e = accountPlan(ctx, db, in.Target)
			} else {
				plan, e = evidencePlan(ctx, db, in.Target)
			}
			if e != nil {
				return e
			}
		}
		tx, e := command.LockPlan(ctx, db, plan, s.cfg.Command.LockTimeout)
		if e != nil {
			return e
		}
		if exists > 0 {
			var fresh command.Discovery
			if in.Scope == "account" {
				fresh, e = accountPlan(ctx, db, in.Target)
			} else {
				fresh, e = evidencePlan(ctx, db, in.Target)
			}
			if e != nil {
				return e
			}
			if !equalPlan(plan, fresh) {
				return command.ErrRetry
			}
		}
		var jobs []entity.DeletionJob
		if e = db.Where("job_id=?", in.ID).Clauses(clause.Locking{Strength: "UPDATE"}).Find(&jobs).Error; e != nil {
			return e
		}
		if len(jobs) > 0 && (jobs[0].Scope != in.Scope || jobs[0].OnlineCleanup != in.OnlineCleanup || (jobs[0].TargetRef != nil && *jobs[0].TargetRef != in.Target)) {
			return command.ErrUnavailable
		}
		if len(jobs) > 0 && exists > 0 && in.Scope == "account" && jobs[0].Phase != "completed" {
			// 恢复的未完成回执也不能使活动主体或新增对象跳过屏障。
			if e = activateAccount(ctx, tx, in.Target); e != nil {
				return e
			}
		}
		if len(jobs) > 0 {
			remaining := exists
			if in.Scope == "account" {
				remaining, e = AccountRemaining(ctx, db, in.Target)
				if e != nil {
					return e
				}
			}
			// 恢复中的verifying/completed回执不能越过重新出现的主体或普通副本。
			// 显式灾备恢复需要重验外部存储，即便恢复后的数据库仍有完成标志。
			replayObjects := in.OnlineCleanup && round != nil &&
				(jobs[0].RecoveryRound == nil || *jobs[0].RecoveryRound != *round)
			// 与重置屏障同一事务标记轮次。重试时仍逐项检查数据库残留，
			// 但不会重建同轮正在核验的明细，也不重置本轮已经完成的任务。
			if replayObjects {
				if e = db.Model(&jobs[0]).Update("recovery_round", *round).Error; e != nil {
					return e
				}
			}
			if (remaining == 0 && !replayObjects) || (jobs[0].Phase != "completed" && jobs[0].Phase != "verifying") {
				return nil
			}
			if exists > 0 {
				if in.Scope == "account" {
					e = activateAccount(ctx, tx, in.Target)
				} else {
					e = activateEvidence(ctx, db, in.Target)
				}
				if e != nil {
					return e
				}
			}
			var subject *string
			if in.Scope == "account" && exists > 0 {
				subject = &in.Target
			}
			return db.Model(&entity.DeletionJob{}).Where("job_id=?", in.ID).Updates(map[string]any{
				"objects_verified": false,
				"phase":            "blocked",
				"target_ref":       in.Target,
				"subject_ref":      subject,
				"next_at":          gorm.Expr("clock_timestamp()"),
				"error_code":       nil,
			}).Error
		}
		if exists > 0 {
			if in.Scope == "account" {
				e = activateAccount(ctx, tx, in.Target)
			} else {
				e = activateEvidence(ctx, db, in.Target)
			}
			if e != nil {
				return e
			}
		}
		if in.Scope == "account" && exists == 0 {
			// 恢复较新快照时主体已不存在，仍建立工作完成恢复账本确认，避免遗漏持久意图。
			return db.Create(&entity.DeletionJob{
				RecoveryRound: round,
				OnlineCleanup: in.OnlineCleanup,
				JobID:         in.ID,
				Scope:         in.Scope,
				TargetRef:     &in.Target,
				Phase:         "blocked",
				// 旧意图没有原期限时零毫秒已过期，不能通过恢复重开匿名访问。
				ExpiresAt: time.UnixMilli(in.ReceiptDeadline),
			}).Error
		}
		if e = s.createJob(db, in); e != nil {
			return e
		}
		if in.OnlineCleanup && round != nil {
			return db.Model(&entity.DeletionJob{}).Where("job_id=?", in.ID).Update("recovery_round", *round).Error
		}
		return nil
	})
}

// ProcessNext 每次处理一个到期持久工作，先封存新版账号的对象清单，再清数据库和核验外部删除。
// 最终事务重取主体/资源锁和工作锁，并复核持久意图，避免并发重复清理或旧状态复活。
func (s *Service) ProcessNext(ctx context.Context, scope string) (processed bool, err error) {
	defer s.done("cleanup.next", "", time.Now(), &err)
	ctx, stop := context.WithTimeout(ctx, 3*s.cfg.Command.Timeout)
	defer stop()
	if scope != "account" && scope != "evidence" {
		return false, command.ErrInvalid
	}
	var job entity.DeletionJob
	bounded, cancel := context.WithTimeout(ctx, s.cfg.Command.Timeout)
	e := s.db.WithContext(bounded).Where("scope=? AND phase<>'completed' AND next_at<=clock_timestamp()", scope).Order("next_at,job_id").Take(&job).Error
	cancel()
	if errors.Is(e, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	if job.TargetRef == nil {
		return true, command.ErrUnavailable
	}
	processed = true
	in := Intent{
		ID: job.JobID, Scope: scope, Target: *job.TargetRef,
		SourceModule: job.SourceModule, OnlineCleanup: job.OnlineCleanup,
	}
	if job.Phase == "verifying" {
		return true, s.finish(ctx, in.ID)
	}
	// 没有已持久意图绝不能执行破坏操作；工作只由受理或独立日志恢复创建。
	redactions, e := s.prepareRedactions(ctx, in)
	if e != nil {
		return true, s.deferJob(ctx, in.ID, "privacy_redaction_unavailable")
	}
	treeRedactions, e := s.prepareWhisperRedactions(ctx, in)
	if e != nil {
		return true, s.deferJob(ctx, in.ID, "privacy_redaction_unavailable")
	}
	wishRedactions, e := s.prepareWishCommentRedactions(ctx, in)
	if e != nil {
		return true, s.deferJob(ctx, in.ID, "privacy_redaction_unavailable")
	}
	bounded, cancel = context.WithTimeout(ctx, s.cfg.Command.Timeout)
	defer cancel()
	err = s.db.WithContext(bounded).Transaction(func(db *gorm.DB) error {
		if scope == "account" {
			if e := db.Exec("SELECT pg_advisory_xact_lock(624109174)").Error; e != nil {
				return e
			}
		}
		var plan command.Discovery
		var e error
		var exists int64
		model := any(&entity.Account{})
		if scope == "evidence" {
			model = &entity.EvidenceCase{}
		}
		if e = db.Model(model).Where("id=?", in.Target).Count(&exists).Error; e != nil {
			return e
		}
		if exists > 0 {
			if scope == "account" {
				plan, e = accountPlan(bounded, db, in.Target)
			} else {
				plan, e = evidencePlan(bounded, db, in.Target)
			}
			if e != nil {
				return e
			}
		}
		_, e = command.LockPlan(bounded, db, plan, s.cfg.Command.LockTimeout)
		if e != nil {
			return e
		}
		if exists > 0 {
			var fresh command.Discovery
			if scope == "account" {
				fresh, e = accountPlan(bounded, db, in.Target)
			} else {
				fresh, e = evidencePlan(bounded, db, in.Target)
			}
			if e != nil {
				return e
			}
			if !equalPlan(plan, fresh) {
				return command.ErrRetry
			}
		}
		var current entity.DeletionJob
		if e = db.Where("job_id=?", in.ID).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&current).Error; e != nil {
			return e
		}
		if current.Phase == "completed" || current.Phase == "verifying" {
			return nil
		}
		if current.TargetRef == nil || *current.TargetRef != in.Target || current.OnlineCleanup != in.OnlineCleanup {
			return command.ErrConflict
		}
		var objects objectManifest
		// 防止恢复程序或错误装配把仍活动主体当作可删目标。
		if exists > 0 {
			if scope == "account" {
				var a entity.Account
				if e = db.Where("id=? AND lifecycle='deleting'", in.Target).Take(&a).Error; e != nil {
					return e
				}
				if e = s.applyRedactions(bounded, db, redactions); e != nil {
					return e
				}
				if e = s.applyWhisperRedactions(bounded, db, treeRedactions); e != nil {
					return e
				}
				if e = s.applyWishCommentRedactions(bounded, db, wishRedactions); e != nil {
					return e
				}
				if in.OnlineCleanup {
					objects, e = s.stageObjects(bounded, db, in)
					if e != nil {
						return e
					}
				}
				e = cleanAccount(db, in.Target)
			} else {
				var ec entity.EvidenceCase
				if e = db.Where("id=? AND status='deletion_pending'", in.Target).Take(&ec).Error; e != nil {
					return e
				}
				e = cleanEvidence(db, in.Target)
			}
			if e != nil {
				return e
			}
		}
		if scope == "account" {
			if exists == 0 {
				if in.OnlineCleanup {
					objects, e = s.stageObjects(bounded, db, in)
					if e != nil {
						return e
					}
				}
				if e = cleanAccount(db, in.Target); e != nil {
					return e
				}
			}
			if in.OnlineCleanup {
				if e = releaseInventory(db, objects); e != nil {
					return e
				}
			}
			remaining, e := AccountRemaining(bounded, db, in.Target)
			if e != nil {
				return e
			}
			if remaining != 0 {
				return command.ErrUnavailable
			}
		}
		return db.Model(&entity.DeletionJob{}).Where("job_id=?", in.ID).
			Updates(map[string]any{"phase": "verifying", "subject_ref": nil, "error_code": nil, "remaining_counts": emptyJSON()}).
			Error
	})
	if err != nil {
		_ = s.deferJob(ctx, in.ID, "database_cleanup_unavailable")
		return true, err
	}
	err = s.finish(ctx, in.ID)
	return
}

func (s *Service) finish(ctx context.Context, id string) error {
	// 完成回执前再核对普通残留，恢复快照或前序清理失败不得被确认为完成。
	var job entity.DeletionJob
	if err := s.db.WithContext(ctx).Where("job_id=?", id).Take(&job).Error; err != nil {
		return err
	}
	if job.Phase == "completed" {
		return nil
	}
	if job.OnlineCleanup {
		return s.advanceObjects(ctx, job)
	}
	if job.Scope == "account" && job.TargetRef != nil {
		remaining, err := AccountRemaining(ctx, s.db, *job.TargetRef)
		if err != nil || remaining != 0 {
			return s.deferJob(ctx, id, "database_cleanup_unavailable")
		}
	}
	// 先确认恢复日志，再清空业务目标；两者之间崩溃由verifying工作继续，不提前报告完成。
	if e := s.journal.Confirm(ctx, id); e != nil {
		return s.deferJob(ctx, id, "journal_confirmation_unavailable")
	}
	bounded, cancel := context.WithTimeout(ctx, s.cfg.Command.Timeout)
	defer cancel()
	return s.db.WithContext(bounded).Model(&entity.DeletionJob{}).
		Where("job_id=? AND phase='verifying'", id).
		Updates(map[string]any{"phase": "completed", "target_ref": nil, "error_code": nil}).
		Error
}

func (s *Service) deferJob(ctx context.Context, id, code string) error {
	bounded, cancel := context.WithTimeout(ctx, s.cfg.Command.Timeout)
	defer cancel()
	// 重试按任务累计失败次数退避，封顶为基础等待的 64 倍。历史任务沿用原间隔。
	var job entity.DeletionJob
	returning := clause.Returning{Columns: []clause.Column{{Name: "online_cleanup"}, {Name: "attempts"}}}
	if e := s.db.WithContext(bounded).Model(&job).Clauses(returning).Where("job_id=? AND phase<>'completed'", id).Updates(map[string]any{
		"error_code": code,
		"attempts":   gorm.Expr("attempts+1"),
		"next_at":    gorm.Expr("clock_timestamp()+(? * CASE WHEN online_cleanup THEN (1 << LEAST(attempts,6)) ELSE 1 END * interval '1 millisecond')", s.cfg.RetryDelay.Milliseconds()),
	}).Error; e != nil {
		return e
	}
	if job.OnlineCleanup && job.Attempts >= 3 {
		s.warnDelayedCleanup(bounded, code, job.Attempts)
	}
	return command.ErrUnavailable
}

// Run 显式启动串行有界清理；取消后等待在途操作返回，宿主随后才能释放连接池。
func (s *Service) Run(ctx context.Context, scope string, interval time.Duration) (err error) {
	defer s.done("worker.run", "", time.Now(), &err)
	if interval < time.Millisecond || (scope != "account" && scope != "evidence") {
		return command.ErrInvalid
	}
	// 冷启动也重查已确认意图的数据库残留，避免恢复了旧库后只处理待办。
	// 只有显式恢复才重新发起所有已完成的外部删除。
	after := ""
	for {
		next, e := s.reapply(ctx, after, 100, scope, nil)
		if e != nil {
			return e
		}
		if next == "" {
			break
		}
		after = next
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	after = ""
	for {
		if ctx.Err() != nil {
			return nil
		}
		next, e := s.Reconcile(ctx, after, 100, scope)
		if e == nil || next != "" {
			after = next
		}
		start := time.Now()
		processed, scanErr := s.ProcessNext(ctx, scope)
		result := "empty"
		switch {
		case scanErr != nil:
			result = "failure"
		case processed:
			result = "applied"
		}
		s.logger.Info("清理扫描结果",
			zap.String("event", "scan_result"),
			zap.String("scanner", "delete_"+scope),
			zap.String("result", result),
			zap.Bool("failed", scanErr != nil),
			zap.Duration("duration", time.Since(start)),
		)
		if scope == "account" && s.cfg.AvatarObjects != nil {
			_ = s.cleanNextAvatar(ctx)
		}
		if scope == "account" {
			_ = s.cleanTaskBoxImages(ctx)
		}
		if scope == "account" && s.cfg.WishImageObjects != nil {
			_ = s.cleanNextWishImage(ctx)
		}
		if scope == "account" && s.cfg.WhisperImageObjects != nil {
			_ = s.cleanNextWhisperImage(ctx)
		}
		if scope == "account" && s.cfg.ResourceObjects != nil {
			_ = s.cleanNextResourceFile(ctx)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// Recover 仅供隔离恢复调度读取全部日志（含已完成删除）并重建屏障/清理工作。
// 返回游标仅表示扫描位置；不自动开放网络、消费者或清除恢复日志，也不代替全副本核验。
func (s *Service) Recover(ctx context.Context, after string, limit int, scope string) (next string, err error) {
	round := uuid.NewString()
	return s.reapply(ctx, after, limit, scope, &round)
}

// RecoverAccountRound 使用显式恢复进程持久化的轮次处理一页，只有本轮任务可以接续明细。
func (s *Service) RecoverAccountRound(ctx context.Context, after string, limit int, round string) (string, error) {
	if !validID(round) {
		return "", command.ErrInvalid
	}
	return s.reapply(ctx, after, limit, "account", &round)
}

func (s *Service) reapply(ctx context.Context, after string, limit int, scope string, round *string) (next string, err error) {
	defer s.done("recovery.reapply", "", time.Now(), &err)
	if scope != "account" && scope != "evidence" {
		return "", command.ErrInvalid
	}
	reader, ok := s.journal.(interface {
		AllIntents(context.Context, string, int) ([]Intent, error)
	})
	if !ok {
		return "", command.ErrUnavailable
	}
	rows, e := reader.AllIntents(ctx, after, limit)
	if e != nil {
		return "", e
	}
	for _, in := range rows {
		next = in.ID
		if in.Scope != scope {
			continue
		}
		if e = s.reconcileOne(ctx, in, round); e != nil && err == nil {
			err = e
		}
	}
	if len(rows) < limit {
		next = ""
	}
	return
}
