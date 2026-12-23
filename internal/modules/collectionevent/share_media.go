package collectionevent

import (
	"context"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// 素材目录只保护草稿和当前线上版。历史外键保留图片版本，目录逻辑删除后历史版无法恢复。
const shareReferenceSQL = `
    SELECT 'share_draft' AS kind, s.id, '分享配置草稿' AS title, false AS online, v.id AS image_asset_id
      FROM public.share_config_state s
      JOIN public.community_banner_asset_images v ON v.id=s.image_asset_id
     WHERE v.asset_id=?
    UNION ALL
    SELECT 'share_published', s.id, '分享配置线上版', true, v.id
      FROM public.share_config_state s
      JOIN public.share_config_releases r ON r.revision=s.live_revision
      JOIN public.community_banner_asset_images v ON v.id=r.image_asset_id
     WHERE v.asset_id=?`

func (s *Service) shareAssetValid(ctx context.Context, hero ShareHero) bool {
	if hero.ImageAssetID == "" {
		return true
	}
	_, err := s.prepareAsset(ctx, s.db.WithContext(ctx), hero.ImageAssetID)
	return err == nil
}

func checkPublishedImage(db *gorm.DB, id string, revision int64, lock bool) error {
	var row entity.ShareConfigState
	query := db.Select("id").Where("id=? AND live_revision=?", shareConfigID, revision).
		Where("EXISTS (SELECT 1 FROM public.share_config_releases WHERE revision=? AND image_asset_id=?)", revision, id)
	if lock {
		query = query.Clauses(clause.Locking{Strength: "SHARE"})
	}
	return dbError(query.Take(&row).Error)
}

// PublishedShareImage 只读取当前版精确绑定的图片，不向草稿、旧版本或任意素材开放。
func (s *Service) PublishedShareImage(ctx context.Context, id string, revision int64) (Image, error) {
	if !imageID(id) || revision < 1 {
		return Image{}, command.ErrNotFound
	}
	db := s.db.WithContext(ctx)
	if err := checkPublishedImage(db, id, revision, false); err != nil {
		return Image{}, err
	}
	row, err := bindingImage(db, id, false)
	if err != nil {
		return Image{}, err
	}
	image, err := s.readAssetImage(ctx, row)
	if err == nil {
		// 存储读取期间可能已换版。沿用写入时的目录、配置锁序，核对版本及实际对象。
		err = db.Transaction(func(tx *gorm.DB) error {
			if err := confirmAsset(tx, id, row, nil); err != nil {
				return err
			}
			return checkPublishedImage(tx, id, revision, true)
		})
	}
	if err != nil {
		clear(image.Data)
		if errors.Is(err, command.ErrBannerImageInvalid) {
			return Image{}, command.ErrNotFound
		}
		return Image{}, err
	}
	return image, nil
}
