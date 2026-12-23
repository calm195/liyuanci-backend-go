package wish

import (
	"context"
	"math"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

func requiresLimitedRevision(ctx context.Context, db *gorm.DB, row entity.Wish) (bool, error) {
	if row.RevisionContentVersion != nil {
		return true, nil
	}
	if !row.OperationalHidden {
		return false, nil
	}
	switch State(row.State) {
	case Matching, Realized, Fulfilled:
		return true, nil
	case Published:
		if p := pageFrom(ctx); p != nil {
			return p.flags[row.ID].HasApplications, nil
		}
		var active int64
		err := db.WithContext(ctx).Model(&entity.Application{}).Where("wish_id=? AND status IN ?", row.ID,
			[]string{"pending_scan", "pending_review", "active", "accepted"}).Limit(1).Count(&active).Error
		return active > 0, err
	default:
		return false, nil
	}
}

// AgreementApplies 判断旧应愿是否仍绑定同一约定。普通改稿仍按精确版本失效。
func AgreementApplies(row entity.Wish, source int64) bool {
	return row.CurrentContentVersion == source || row.AgreementSinceVersion != nil &&
		source >= *row.AgreementSinceVersion && source <= row.CurrentContentVersion
}

func (s *Service) applyLimitedRevision(ctx context.Context, tx *command.Tx, rid string, approved aggregate, change Change, input *ContentInput, waiver *int64) error {
	if change.ExpectedVersion != approved.row.Version {
		return command.ErrVersionConflict
	}
	if !manageable(approved.owner, approved.snapshot, change.Action) || approved.row.Version == math.MaxInt64 {
		return command.ErrForbidden
	}
	db := tx.DB().WithContext(ctx)
	pending := approved.row.RevisionContentVersion
	if change.Action == SubmitReview {
		if pending == nil || change.ExpectedContentVersion != *pending {
			return command.ErrVersionConflict
		}
		candidate, err := readAggregateVersion(ctx, db, approved.row.ID, false, *pending)
		if err != nil {
			return err
		}
		if candidate.task != nil && candidate.task.Status != "rejected" && candidate.task.Status != "obsolete" && candidate.task.Status != "cancelled" {
			return command.ErrConflict
		}
		body, err := s.readWishContent(ctx, candidate)
		if err != nil {
			return err
		}
		var manual bool
		if s.publicText != nil {
			manual, err = s.checkWishText(ctx, tx, candidate, body)
			if err != nil {
				return err
			}
		}
		if err = s.enqueueWishReview(ctx, tx, candidate, waiver, manual); err != nil {
			return err
		}
		return db.Model(&entity.Wish{}).Where("id=?", approved.row.ID).Update("version", gorm.Expr("version+1")).Error
	}
	if input == nil || change.RefreshExpiry {
		return command.ErrInvalid
	}
	content, err := s.readWishContent(ctx, approved)
	if err != nil {
		return err
	}
	if input.Category != content.Category || input.Campus != content.Campus ||
		input.IdentityMode != "" && input.IdentityMode != content.IdentityMode ||
		input.DurationDays != nil && *input.DurationDays != content.DurationDays ||
		input.RewardMethod != nil && *input.RewardMethod != content.RewardMethod ||
		input.RewardText != "" && input.RewardText != content.RewardText {
		return command.ErrConflict
	}
	previous := approved.content.ContentVersion
	if pending != nil {
		previous = *pending
		if err := supersedeWishRevision(ctx, tx, approved.row.ID, previous); err != nil {
			return err
		}
	}
	if input.ImageIDs == nil {
		var refs []entity.WishVersionImage
		if err := db.Where("wish_id=? AND content_version=?", approved.row.ID, previous).Order("position").Find(&refs).Error; err != nil {
			return err
		}
		input.ImageIDs = make([]string, 0, len(refs))
		for _, ref := range refs {
			input.ImageIDs = append(input.ImageIDs, ref.ImageID)
		}
	}
	// 只校验可改内容和原约定的固定枚举。历史身份标签保持原版本，现行读取规则仍可降级。
	toValidate := ContentInput{
		Category: content.Category, Campus: content.Campus, IdentityMode: content.IdentityMode,
		RewardMethod: &content.RewardMethod, RewardText: content.RewardText, DurationDays: &content.DurationDays,
		Title: input.Title, Body: input.Body, ImageIDs: input.ImageIDs,
	}
	validated, err := s.policy.ValidateContent(ctx, rid, toValidate)
	if err != nil {
		return err
	}
	content.Title, content.Body, content.ImageIDs = validated.Title, validated.Body, validated.ImageIDs
	var version int64
	if err = db.Model(&entity.WishVersion{}).Where("wish_id=?", approved.row.ID).Select("max(content_version)").Scan(&version).Error; err != nil {
		return err
	}
	if version == math.MaxInt64 {
		return command.ErrConflict
	}
	version++
	if err = s.storeWishVersion(ctx, tx, approved.row.ID, approved.row.OwnerID, previous, version, content, *input); err != nil {
		return err
	}
	return db.Model(&entity.Wish{}).Where("id=?", approved.row.ID).Updates(map[string]any{
		"revision_content_version": version, "version": gorm.Expr("version+1"),
	}).Error
}

func supersedeWishRevision(ctx context.Context, tx *command.Tx, id string, version int64) error {
	db := tx.DB().WithContext(ctx)
	var row struct {
		ID           string
		ReviewTaskID *string
	}
	err := db.Table("public.content_registry c").Select("c.id,v.review_task_id").
		Joins("JOIN public.wish_versions v ON v.wish_id=c.entity_id AND v.content_version=c.content_version").
		Where("c.kind='wish' AND c.entity_id=? AND c.content_version=?", id, version).Take(&row).Error
	if err != nil {
		return err
	}
	if row.ReviewTaskID != nil {
		if err := db.Model(&entity.ModerationTask{}).Where("id=?", *row.ReviewTaskID).
			Updates(map[string]any{"status": "obsolete", "version": gorm.Expr("version+1")}).Error; err != nil {
			return err
		}
		if err := obsoleteWork(ctx, tx, "moderation_task", []string{*row.ReviewTaskID}); err != nil {
			return err
		}
	}
	if err := db.Model(&entity.ContentRegistry{}).Where("id=?", row.ID).Update("status", "obsolete").Error; err != nil {
		return err
	}
	return db.Model(&entity.WishVersion{}).Where("wish_id=? AND content_version=?", id, version).
		Update("moderation_status", "obsolete").Error
}
