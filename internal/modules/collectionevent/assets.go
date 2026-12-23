package collectionevent

import (
	"context"
	"embed"
	"strings"
	"unicode"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
)

//go:embed assets/*.png assets/home-hero-original.jpg
var assetFiles embed.FS

const (
	originalHeroAssetID = "59a00000-0000-4000-8000-000000000003"
	originalHeroImageID = "home-hero-original"
)

func builtinImage(id string) bool {
	return id == "pavilion" || id == "koi" || id == originalHeroImageID
}

func imageID(id string) bool { return builtinImage(id) || validID(id) }

func publicImageURL(id string) string { return "/api/v1/home/banner-assets/" + id }

func previewImageURL(id string) string { return "/api/v1/admin/home/banner-asset-images/" + id }

// Asset 保留旧管理端的预置图选择字段。
type Asset struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	ImageURL string `json:"image_url"`
}

// LibraryAsset 返回当前可选图片和整个素材的引用数量。
type LibraryAsset struct {
	ID             string `json:"asset_id"`
	Version        int64  `json:"version"`
	ImageAssetID   string `json:"image_asset_id"`
	Title          string `json:"title"`
	PreviewURL     string `json:"preview_url"`
	ReferenceCount int    `json:"reference_count"`
	Protected      bool   `json:"protected,omitempty"`
}

// AssetReference 定位仍在使用某个图片版本的轮播、固定首图或分享配置。
type AssetReference struct {
	Kind         string `json:"kind"`
	ID           string `json:"id"`
	Title        string `json:"title"`
	Online       bool   `json:"online"`
	ImageAssetID string `json:"image_asset_id"`
}

// AssetVersion 返回可供运营预览的不可变图片版本。
type AssetVersion struct {
	ImageAssetID string `json:"image_asset_id"`
	PreviewURL   string `json:"preview_url"`
}

// AssetDetail 返回素材全部有效引用与历史版本。
type AssetDetail struct {
	LibraryAsset
	Versions        []AssetVersion   `json:"versions"`
	References      []AssetReference `json:"references"`
	ShareReferences []AssetReference `json:"share_references"`
}

// AssetRename 仅修改素材目录的显示名称。
type AssetRename struct {
	Title           string `json:"title"`
	ExpectedVersion int64  `json:"expected_version"`
}

// DeleteInput 校验删除操作所看到的版本。
type DeleteInput struct {
	ExpectedVersion int64 `json:"expected_version"`
}

// Deleted 确认当前对象已移除且可核实原请求。
type Deleted struct {
	ID      string `json:"id"`
	Version int64  `json:"version"`
	Deleted bool   `json:"deleted"`
}

func boundedText(value string, limit int) bool {
	return validText(value) && utf8.RuneCountInString(value) <= limit &&
		strings.IndexFunc(value, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }) < 0
}

func assetRow(db *gorm.DB, id string, lock bool) (row entity.CommunityBannerAsset, err error) {
	lookup := db.Where("id = ?", id)
	if lock {
		lookup = lookup.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err = dbError(lookup.Take(&row).Error)
	return
}

// 任何新增绑定均先锁素材目录，再改轮播/首图。删除也使用此锁检查全部版本。
func bindingImage(db *gorm.DB, id string, lock bool) (row entity.CommunityBannerAssetImage, err error) {
	if !imageID(id) {
		return row, command.ErrNotFound
	}
	if err = dbError(db.Where("id = ?", id).Take(&row).Error); err != nil {
		return
	}
	asset, err := assetRow(db, row.AssetID, lock)
	if err == nil && asset.Deleted {
		err = command.ErrNotFound
	}
	return
}

func libraryProjection(row entity.CommunityBannerAsset, count int) LibraryAsset {
	return LibraryAsset{
		ID: row.ID, Version: row.Version, Title: row.Title, ImageAssetID: row.CurrentImageID,
		PreviewURL: previewImageURL(row.CurrentImageID), ReferenceCount: count, Protected: row.ID == originalHeroAssetID,
	}
}

const assetReferenceSQL = `
		SELECT 'banner' AS kind, b.id, b.title, b.online, b.image_asset_id
		  FROM public.community_home_banners b
		  JOIN public.community_banner_asset_images v ON v.id = b.image_asset_id
		 WHERE v.asset_id = ? AND NOT b.deleted
		UNION ALL
		SELECT 'hero', h.id, '固定首图', true, v.id
		  FROM public.community_home_heroes h
		  JOIN public.community_banner_asset_images v ON v.id = COALESCE(h.image_asset_id, '` + originalHeroImageID + `')
		 WHERE v.asset_id = ?`

func assetReferences(db *gorm.DB, id string) (out []AssetReference, err error) {
	out = []AssetReference{}
	err = db.Raw(assetReferenceSQL+" ORDER BY kind, id", id, id).Scan(&out).Error
	return
}

func assetReferenceCount(db *gorm.DB, id string) (count int, err error) {
	query := "SELECT count(*) FROM (" + assetReferenceSQL + " UNION ALL " + shareReferenceSQL + ") AS asset_references"
	err = db.Raw(query, id, id, id, id).Scan(&count).Error
	return
}

// AdminAssets 返回仍有效的预置图。上传图的后台预览走权限校验接口。
func (s *Service) AdminAssets(ctx context.Context, token string) (out Page[Asset], err error) {
	err = s.admin(ctx, token, adminauth.ManageHomeBanners, func(db *gorm.DB, _ command.Actor) error {
		out.Items = []Asset{}
		for _, id := range []string{"pavilion", "koi"} {
			image, err := bindingImage(db, id, false)
			if err == command.ErrNotFound {
				continue
			}
			if err != nil {
				return err
			}
			material, err := assetRow(db, image.AssetID, false)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, Asset{ID: id, Title: material.Title, ImageURL: publicImageURL(id)})
		}
		return nil
	})
	return
}

// AssetLibrary 按名称查询目录，游标限制在当前操作者和筛选范围内。
func (s *Service) AssetLibrary(ctx context.Context, token, keyword, next string, limit int) (out Page[LibraryAsset], err error) {
	keyword = strings.ToLower(strings.TrimSpace(keyword))
	if limit < 1 || limit > 50 || (keyword != "" && !boundedText(keyword, 120)) {
		return out, command.ErrInvalid
	}
	err = s.admin(ctx, token, adminauth.ManageHomeBanners, func(db *gorm.DB, actor command.Actor) error {
		scope := "banner-assets:" + actor.ID + ":" + keyword
		q := db.Where("NOT deleted")
		if keyword != "" {
			q = q.Where("strpos(lower(title), ?) > 0", keyword)
		}
		if next != "" {
			last, err := s.decodeCursor(next, scope)
			if err != nil {
				return err
			}
			q = q.Where("(created_at, id) < (?, ?)", last.At, last.ID)
		}
		var rows []entity.CommunityBannerAsset
		if err := q.Order("created_at DESC, id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) > limit {
			rows = rows[:limit]
			last := rows[len(rows)-1]
			out.NextCursor = s.encodeCursor(cursor{Scope: scope, At: last.CreatedAt, ID: last.ID})
		}
		out.Items = make([]LibraryAsset, 0, len(rows))
		for _, row := range rows {
			references, err := assetReferenceCount(db, row.ID)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, libraryProjection(row, references))
		}
		return nil
	})
	return
}

// AssetDetails 读取各图片版本，以及当前轮播和首图引用。
func (s *Service) AssetDetails(ctx context.Context, token, id string) (out AssetDetail, err error) {
	if !validID(id) {
		return out, command.ErrNotFound
	}
	err = s.admin(ctx, token, adminauth.ManageHomeBanners, func(db *gorm.DB, _ command.Actor) error {
		row, err := assetRow(db, id, false)
		if err != nil {
			return err
		}
		if row.Deleted {
			return command.ErrNotFound
		}
		var images []entity.CommunityBannerAssetImage
		if err = db.Where("asset_id = ?", id).Order("created_at DESC, id DESC").Find(&images).Error; err != nil {
			return err
		}
		out.Versions = make([]AssetVersion, 0, len(images))
		for _, image := range images {
			out.Versions = append(out.Versions, AssetVersion{
				ImageAssetID: image.ID, PreviewURL: previewImageURL(image.ID),
			})
		}
		out.References, err = assetReferences(db, id)
		if err != nil {
			return err
		}
		out.ShareReferences = []AssetReference{}
		err = db.Raw(shareReferenceSQL+" ORDER BY kind", id, id).Scan(&out.ShareReferences).Error
		out.LibraryAsset = libraryProjection(row, len(out.References)+len(out.ShareReferences))
		return err
	})
	return
}

// RenameAsset 更新目录名称，轮播标题及图片绑定保持原值。
func (s *Service) RenameAsset(ctx context.Context, token, key, rid, id string, in AssetRename) (out LibraryAsset, err error) {
	in.Title = strings.TrimSpace(in.Title)
	if !validID(id) || in.ExpectedVersion < 1 || !boundedText(in.Title, 120) {
		return out, command.ErrInvalid
	}
	return s.modifyAsset(ctx, token, key, rid, id, "PATCH", "rename", in, in.ExpectedVersion,
		func(_ *command.Tx, row *entity.CommunityBannerAsset) error {
			row.Title = in.Title
			return nil
		})
}

func (s *Service) modifyAsset(ctx context.Context, token, key, rid, id, method, action string, in any, expected int64,
	update func(*command.Tx, *entity.CommunityBannerAsset) error) (out LibraryAsset, err error) {
	path := "/admin/home/banner-assets/" + id
	if action == "replace" {
		path += "/versions"
	}
	err = s.adminCommand(ctx, token, key, rid, method, path, "collection.asset."+action, adminauth.ManageHomeBanners, in,
		func(tx *command.Tx) (string, error) {
			db := tx.DB()
			row, err := assetRow(db, id, true)
			if err != nil {
				return "", err
			}
			if row.Deleted {
				return "", command.ErrNotFound
			}
			if row.Version != expected {
				return "", command.ErrVersionConflict
			}
			// 恢复默认需要保留可选用的原始首图及图片版本。
			if id == originalHeroAssetID && action != "rename" {
				return "", adminauth.ErrConflict
			}
			before := row
			if err = update(tx, &row); err != nil {
				return "", err
			}
			row.Version++
			if action == "replace" {
				if err = tx.SetResultVersion(row.CurrentImageID, row.Version); err != nil {
					return "", err
				}
			}
			if err = db.Save(&row).Error; err != nil {
				return "", err
			}
			return id, configurationAudit(tx, "asset", id, before, row)
		}, func(tx *command.Tx, ref string) error {
			if action == "replace" {
				out, err = resolveAssetUpload(tx, ref, expected+1)
				return err
			}
			row, err := assetRow(tx.DB(), ref, false)
			if err != nil {
				return err
			}
			refs, err := assetReferenceCount(tx.DB(), ref)
			out = libraryProjection(row, refs)
			return err
		})
	return
}

// DeleteAsset 删除不再被轮播、首图、分享草稿或线上分享配置引用的素材。
func (s *Service) DeleteAsset(ctx context.Context, token, key, rid, id string, in DeleteInput) (Deleted, error) {
	if !validID(id) || in.ExpectedVersion < 1 {
		return Deleted{}, command.ErrInvalid
	}
	out, err := s.modifyAsset(ctx, token, key, rid, id, "DELETE", "delete", in, in.ExpectedVersion,
		func(tx *command.Tx, row *entity.CommunityBannerAsset) error {
			references, err := assetReferenceCount(tx.DB(), row.ID)
			if err != nil {
				return err
			}
			if references > 0 {
				return adminauth.ErrConflict
			}
			row.Deleted = true
			return nil
		})
	return Deleted{ID: out.ID, Version: out.Version, Deleted: err == nil}, err
}
