package wish

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

type aggregate struct {
	event    *entity.TaskBoxEvent
	images   []Image
	row      entity.Wish
	content  entity.WishVersion
	snapshot Snapshot
	owner    Eligibility
	account  entity.Account
	registry entity.ContentRegistry
	task     *entity.ModerationTask
}

func readAggregate(ctx context.Context, db *gorm.DB, id string, includeDeleted bool) (aggregate, error) {
	return readAggregateVersion(ctx, db, id, includeDeleted, 0)
}

func readAggregateVersion(ctx context.Context, db *gorm.DB, id string, includeDeleted bool, version int64) (out aggregate, err error) {
	if p := pageFrom(ctx); p != nil && !includeDeleted {
		return p.aggregate(id, version)
	}
	db = db.WithContext(ctx)
	q := db.Where("id=?", id)
	if !includeDeleted {
		q = q.Where("draft_deleted_at IS NULL")
	}
	if err = q.Take(&out.row).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return out, command.ErrNotFound
	} else if err != nil {
		return out, err
	}
	if out.row.TaskBoxEventID != nil {
		var event entity.TaskBoxEvent
		if err = db.Where("id=?", *out.row.TaskBoxEventID).Take(&event).Error; err != nil {
			return out, err
		}
		out.event = &event
	}
	if err = db.Where("id=?", out.row.OwnerID).Take(&out.account).Error; err != nil {
		return out, err
	}
	if version == 0 {
		version = out.row.CurrentContentVersion
	}
	if err = db.Where("wish_id=? AND content_version=?", id, version).Take(&out.content).Error; err != nil {
		return out, err
	}
	if err = db.Where(
		"kind='wish' AND entity_id=? AND content_version=? AND author_id=?",
		id,
		version,
		out.row.OwnerID,
	).Take(&out.registry).Error; err != nil {
		return out, err
	}
	var penalties int64
	if err = db.Model(&entity.Penalty{}).Where(
		"account_id=? AND action_kind IN ? AND revoked_at IS NULL AND starts_at<=clock_timestamp() AND (ends_at IS NULL OR ends_at>clock_timestamp())",
		out.row.OwnerID,
		[]string{"mute", "ban"},
	).Count(&penalties).Error; err != nil {
		return out, err
	}
	// 检查全部历史精确版本上的有效限制，不能通过编辑生成新注册记录绕过旧限制。
	var restrictions int64
	if err = db.Model(&entity.ContentRestriction{}).Table("public.content_restrictions AS r").
		Joins("JOIN public.content_registry c ON c.id=r.content_id").
		Where("c.kind='wish' AND c.entity_id=? AND r.active", id).
		Count(&restrictions).
		Error; err != nil {
		return out, err
	}
	var holds []entity.PrivacyHold
	if err = db.Where("target_kind='wish' AND target_id=?", id).Find(&holds).Error; err != nil {
		return out, err
	}
	if out.content.ReviewTaskID != nil {
		var task entity.ModerationTask
		if err = db.Where(
			"id=? AND content_id=? AND content_version=?",
			*out.content.ReviewTaskID,
			out.registry.ID,
			out.content.ContentVersion,
		).Take(&task).Error; err != nil {
			return out, err
		}
		out.task = &task
	}
	out.images, err = ReadVersionImages(ctx, db, id, version)
	if err != nil {
		return out, err
	}
	return assembleAggregate(out, penalties > 0, restrictions > 0, holds)
}

// 两种读取方式共用同一套审核、身份和隐私判断。缺失引用不能投影成公开内容。
func assembleAggregate(out aggregate, penalized, restricted bool, holds []entity.PrivacyHold) (aggregate, error) {
	version := out.content.ContentVersion
	out.snapshot = Snapshot{
		TaskBox:          out.event != nil,
		FirstPublishedAt: out.row.FirstPublishedAt,
		PublishIntent:    out.row.PublishIntent,
		State:            State(out.row.State),
		Version:          out.row.Version,
		ContentVersion:   version,
		DurationDays:     int(out.row.DurationDays),
		ExpiresAt:        out.row.ExpiresAt,
		PublishedAt:      out.row.PublishedAt,
		RefreshOnPublish: out.row.RefreshOnPublish,
		RestrictionEpoch: out.row.RestrictionEpoch,
	}
	out.owner = Eligibility{
		Active:            out.account.Lifecycle == "active",
		Verified:          out.account.Verification == "verified",
		PublicationWaived: out.content.VerificationWaiverVersion != nil,
		Restricted:        penalized,
		HideIdentityTags:  out.account.HideIdentityTags,
	}
	out.snapshot.Restricted = restricted
	for _, h := range holds {
		if h.TargetKind != "wish" {
			continue
		}
		if h.HoldEpoch > out.snapshot.HoldEpoch {
			out.snapshot.HoldEpoch = h.HoldEpoch
		}
		out.snapshot.PrivacyHeld = out.snapshot.PrivacyHeld || h.Status == "active"
	}
	if task := out.task; task != nil {
		r := Review{
			ContentVersion: task.ContentVersion,
			HoldEpoch:      task.HoldEpoch,
			Approved: task.Status == "approved" && task.Decision != nil && *task.Decision == "approved" && task.SubjectEpoch == out.account.AuthEpoch &&
				out.registry.Status == "approved" &&
				out.content.ModerationStatus == "approved",
			DetectionCompleted: out.content.SchoolDetectionState == "completed" && out.registry.SchoolDetectionState == "completed",
			SchoolRelated:      out.content.SchoolRelated,
			HumanReviewed:      task.ReviewerID != nil,
		}
		if task.RestrictionEpoch != nil {
			r.RestrictionEpoch = *task.RestrictionEpoch
		}
		if out.content.PublicBody != nil {
			r.PublicBody = *out.content.PublicBody
		}
		if err := json.Unmarshal(out.content.IdentityTags, &r.Tags); err != nil {
			return out, err
		}
		// 注册表和内容检测必须一致，检测器占位标识绝不视为已完成检测。
		if out.content.SchoolDetectionVersion == "pending" || out.registry.SchoolDetectionVersion != out.content.SchoolDetectionVersion ||
			out.registry.SchoolRelated == nil ||
			r.SchoolRelated == nil ||
			*out.registry.SchoolRelated != *r.SchoolRelated {
			r.DetectionCompleted = false
		}
		out.snapshot.Review = r
	}
	return out, nil
}

// discoverWish 在主体guard之前只读发现完整参与者；引擎在取锁后重发现，集合变化会回滚重试。
func discoverWishBase(ctx context.Context, db *gorm.DB, id string) (plan command.Discovery, err error) {
	db = db.WithContext(ctx)
	var row entity.Wish
	if err = db.Where("id=?", id).Take(&row).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return plan, command.ErrNotFound
	} else if err != nil {
		return plan, err
	}
	plan.Accounts = []string{row.OwnerID}
	plan.Resources = []command.Resource{{Kind: command.Wish, ID: id}}
	var apps []entity.Application
	if err = db.Where("wish_id=? AND status IN ?", id, []string{"pending_scan", "pending_review", "active", "accepted"}).
		Order("id").
		Find(&apps).
		Error; err != nil {
		return plan, err
	}
	for _, a := range apps {
		plan.Accounts = append(plan.Accounts, a.ApplicantID)
		plan.Resources = append(plan.Resources, command.Resource{Kind: command.Application, ID: a.ID})
	}
	var tasks []entity.ModerationTask
	if err = db.Model(&entity.ModerationTask{}).Table("public.moderation_tasks AS t").
		Select("t.*").
		Joins("JOIN public.content_registry c ON c.id=t.content_id").
		Where(
			"(c.kind='wish' AND c.entity_id=?) OR (c.kind='application' AND c.entity_id IN (SELECT id FROM public.applications WHERE wish_id=?))",
			id,
			id,
		).Order("t.id").Find(&tasks).Error; err != nil {
		return plan, err
	}
	for _, task := range tasks {
		plan.Resources = append(plan.Resources, command.Resource{Kind: command.ModerationTask, ID: task.ID})
	}
	return plan, nil
}

func storedDuration(state Snapshot) any {
	if state.TaskBox {
		return nil
	}
	return state.DurationDays
}

func saveState(ctx context.Context, tx *command.Tx, current aggregate, next Snapshot) error {
	result := tx.DB().WithContext(ctx).Model(&entity.Wish{}).Where(
		"id=? AND version=? AND draft_deleted_at IS NULL",
		current.row.ID,
		current.row.Version,
	).Updates(map[string]any{
		"state":                   next.State,
		"version":                 next.Version,
		"current_content_version": next.ContentVersion,
		"duration_days":           storedDuration(next),
		"task_box_epoch":          current.row.TaskBoxEpoch,
		"refresh_on_publish":      next.RefreshOnPublish,
		"expires_at":              next.ExpiresAt,
		"published_at":            next.PublishedAt,
		"first_published_at":      next.FirstPublishedAt,
		"publish_intent":          next.PublishIntent,
		"comments_epoch":          gorm.Expr("comments_epoch + ?", boolIncrement(next.ContentVersion != current.row.CurrentContentVersion || next.State == Withdrawn && current.snapshot.State != Withdrawn)),
	})
	if result.Error != nil {
		return result.Error
	}
	if next.ContentVersion != current.row.CurrentContentVersion {
		if err := tx.DB().WithContext(ctx).Model(&entity.Wish{}).Where("id=?", current.row.ID).Update("agreement_since_version", nil).Error; err != nil {
			return err
		}
	}
	if result.RowsAffected != 1 {
		return command.ErrVersionConflict
	}
	return nil
}

// obsoleteWork 在账号/资源锁之后按工作ID锁定；与消费者先业务锁后工作源的顺序一致。
func obsoleteWork(ctx context.Context, tx *command.Tx, targetKind string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	var rows []entity.WorkItem
	db := tx.DB().WithContext(ctx)
	if err := db.Where("target_kind=? AND target_id IN ?", targetKind, ids).
		Order("id").
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Find(&rows).
		Error; err != nil {
		return err
	}
	for _, row := range rows {
		if !slices.Contains([]string{"completed", "cancelled"}, row.Status) {
			if err := db.Model(&entity.WorkItem{}).Where("id=?", row.ID).
				Updates(map[string]any{"status": "cancelled", "lease_until": nil, "version": gorm.Expr("version+1")}).
				Error; err != nil {
				return err
			}
		}
	}
	return nil
}

func invalidate(ctx context.Context, tx *command.Tx, id string, applications, preserveReference bool, reason string) error {
	db := tx.DB().WithContext(ctx)
	var registryIDs []string
	if err := db.Model(&entity.ContentRegistry{}).Where("kind='wish' AND entity_id=?", id).Pluck("id", &registryIDs).Error; err != nil {
		return err
	}
	var tasks []entity.ModerationTask
	if err := db.Where("content_id IN ?", registryIDs).Order("id").Find(&tasks).Error; err != nil {
		return err
	}
	taskIDs := make([]string, 0, len(tasks))
	for _, t := range tasks {
		taskIDs = append(taskIDs, t.ID)
	}
	if err := db.Model(&entity.ModerationTask{}).Where("id IN ?", taskIDs).
		Updates(map[string]any{"status": "obsolete", "version": gorm.Expr("version+1")}).
		Error; err != nil {
		return err
	}
	if err := db.Model(&entity.ContentRegistry{}).Where("id IN ?", registryIDs).Update("status", "obsolete").Error; err != nil {
		return err
	}
	versionUpdates := map[string]any{"moderation_status": "obsolete", "public_body": nil, "public_title": nil, "public_reward_text": nil}
	if preserveReference {
		// 运营隐藏期间只为授权收藏保留最近已审标题；正文、报答和话题继续撤销。
		versionUpdates["public_title"] = gorm.Expr(`CASE
   WHEN moderation_status='approved' AND public_body IS NOT NULL THEN COALESCE(public_title,'未命名心愿')
   WHEN moderation_status='obsolete' THEN public_title
   ELSE NULL END`)
	}
	if err := db.Model(&entity.WishVersion{}).Where("wish_id=?", id).Updates(versionUpdates).Error; err != nil {
		return err
	}
	if err := obsoleteWork(ctx, tx, "moderation_task", taskIDs); err != nil {
		return err
	}
	if applications {
		return invalidateApplications(ctx, tx, id, reason)
	}

	return nil
}

// discoverWish 让心愿修改与互动命令共享完整锁集合，避免失效旧申请时倒序等待账号或案件。
func discoverWish(ctx context.Context, db *gorm.DB, id string) (command.Discovery, error) {
	return DiscoverInteraction(ctx, db, id)
}

func boolIncrement(value bool) int {
	if value {
		return 1
	}
	return 0
}
