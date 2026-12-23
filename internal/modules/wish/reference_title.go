package wish

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// FavoriteReferenceTitle 向仍有收藏的读者返回隐藏心愿当前已审标题，内容和媒体仍按公开规则限制。
func (s *Service) FavoriteReferenceTitle(ctx context.Context, token, rid, id string) (title string, err error) {
	defer s.queryDone("favorite.reference_title", rid, time.Now(), &err)
	if !validWishID(id) {
		return "", command.ErrInvalid
	}
	err = s.readTransaction(ctx, func(db *gorm.DB, now time.Time) error {
		actor, err := currentReader(ctx, db, token, now)
		if err != nil {
			return err
		}
		var count int64
		if err = db.WithContext(ctx).Model(&entity.ContentFavorite{}).Where("account_id=? AND target_kind='wish' AND target_id=?", actor, id).Count(&count).Error; err != nil {
			return err
		}
		if count != 1 {
			return command.ErrNotFound
		}
		current, err := readAggregate(ctx, db, id, false)
		if err != nil {
			return err
		}
		if current.event != nil || !current.row.OperationalHidden || !current.owner.Active || current.owner.Restricted ||
			current.snapshot.Restricted || current.snapshot.PrivacyHeld || current.row.PublishedAt == nil {
			return command.ErrNotFound
		}
		if publicationEligible(current.owner, current.snapshot) && reviewReady(current.snapshot) {
			title = publicTitle(current.content)
			return nil
		}
		result := db.WithContext(ctx).Model(&entity.WishVersion{}).Select("public_title").
			Where("wish_id=? AND moderation_status='obsolete' AND public_title IS NOT NULL AND (? OR verification_waiver_version IS NOT NULL)",
				id, current.owner.Verified).Order("content_version DESC").Limit(1).Scan(&title)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return command.ErrNotFound
		}
		return nil
	})
	return
}
