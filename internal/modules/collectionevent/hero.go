package collectionevent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
)

const heroID = "59b00000-0000-4000-8000-000000000001"

// HeroCrop 以背景图铺满展示区为基准保存缩放原点和倍数。
type HeroCrop struct {
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	Scale float64 `json:"scale"`
}

// UnmarshalJSON 要求传入的取景对象包含唯一且完整的坐标，显式零值有效。
func (crop *HeroCrop) UnmarshalJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	open, err := decoder.Token()
	if err != nil || open != json.Delim('{') {
		return command.ErrInvalid
	}
	var next HeroCrop
	fields := map[string]*float64{"x": &next.X, "y": &next.Y, "scale": &next.Scale}
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		destination := fields[name]
		if err != nil || !ok || destination == nil {
			return command.ErrInvalid
		}
		var value *float64
		if decoder.Decode(&value) != nil || value == nil {
			return command.ErrInvalid
		}
		*destination = *value
		delete(fields, name)
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || len(fields) != 0 {
		return command.ErrInvalid
	}
	*crop = next
	return nil
}

func (crop HeroCrop) valid() bool {
	return crop.X >= 0 && crop.X <= 100 && crop.Y >= 0 && crop.Y <= 100 &&
		crop.Scale >= 1 && crop.Scale <= 3
}

func defaultHeroCrop() HeroCrop { return HeroCrop{X: 50, Y: 50, Scale: 1} }

// HeroInput 将固定首图配置为默认或发布一套新图文。
type HeroInput struct {
	Mode            string    `json:"mode"`
	ImageAssetID    string    `json:"image_asset_id,omitempty"`
	Kicker          string    `json:"kicker,omitempty"`
	Title           string    `json:"title,omitempty"`
	Subtitle        string    `json:"subtitle,omitempty"`
	ExpectedVersion int64     `json:"expected_version"`
	Crop            *HeroCrop `json:"crop,omitempty"`
}

// Hero 表示当前首图，管理端可读取具体图片版本和受限预览。
type Hero struct {
	Mode         string   `json:"mode"`
	Version      int64    `json:"version"`
	ImageAssetID string   `json:"image_asset_id,omitempty"`
	ImageURL     string   `json:"image_url,omitempty"`
	PreviewURL   string   `json:"preview_url,omitempty"`
	Kicker       string   `json:"kicker,omitempty"`
	Title        string   `json:"title,omitempty"`
	Subtitle     string   `json:"subtitle,omitempty"`
	Crop         HeroCrop `json:"crop,omitzero"`
}

func heroRow(db *gorm.DB, lock bool) (row entity.CommunityHomeHero, err error) {
	lookup := db.Where("id = ?", heroID)
	if lock {
		lookup = lookup.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err = dbError(lookup.Take(&row).Error)
	return
}

func heroProjection(row entity.CommunityHomeHero, admin bool) Hero {
	out := Hero{Mode: "default", Version: row.Version}
	if row.ImageAssetID == nil {
		if admin {
			out.Crop = defaultHeroCrop()
			out.ImageAssetID = originalHeroImageID
			out.PreviewURL = previewImageURL(originalHeroImageID)
		}
		return out
	}
	out.Mode = "custom"
	out.Crop = HeroCrop{X: row.CropX, Y: row.CropY, Scale: row.CropScale}
	out.Kicker, out.Title, out.Subtitle = row.Kicker, row.Title, row.Subtitle
	if admin {
		out.ImageAssetID = *row.ImageAssetID
		out.PreviewURL = previewImageURL(*row.ImageAssetID)
	} else {
		out.ImageURL = publicImageURL(*row.ImageAssetID)
	}
	return out
}

// HomeHero 读取固定首图配置，保持运营轮播列表只包含运营项。
func (s *Service) HomeHero(ctx context.Context, token string, admin bool) (out Hero, err error) {
	read := func(db *gorm.DB, _ command.Actor) error {
		row, e := heroRow(db, false)
		if e == nil {
			out = heroProjection(row, admin)
		}
		return e
	}
	if admin {
		err = s.admin(ctx, token, adminauth.ManageHomeBanners, read)
	} else {
		db := s.db.WithContext(ctx)
		row, e := heroRow(db, false)
		if e != nil {
			return out, e
		}
		out = heroProjection(row, false)
		if row.ImageAssetID != nil {
			if _, e = s.prepareAsset(ctx, db, *row.ImageAssetID); e != nil {
				out = Hero{Mode: "default", Version: row.Version}
			}
		}
	}
	return
}

func heroText(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	return strings.TrimFunc(strings.ReplaceAll(value, "\r", "\n"), formSpace)
}

func validHeroInput(in HeroInput) bool {
	switch in.Mode {
	case "default":
		return in.ImageAssetID == "" && in.Kicker == "" && in.Title == "" && in.Subtitle == "" && in.Crop == nil
	case "custom":
		return imageID(in.ImageAssetID) && boundedText(in.Kicker, 80) &&
			boundedText(in.Title, 120) && boundedText(in.Subtitle, 160) && (in.Crop == nil || in.Crop.valid())
	default:
		return false
	}
}

// SaveHero 发布图文或恢复包内默认，统一锁定选图和配置版本。
func (s *Service) SaveHero(ctx context.Context, token, key, rid string, in HeroInput) (out Hero, err error) {
	if in.ExpectedVersion < 1 {
		return out, command.ErrInvalid
	}
	// 保留既有回执的请求摘要。本文案规范只用于首次写入。
	request := in
	request.Kicker, request.Title, request.Subtitle = strings.TrimSpace(in.Kicker), strings.TrimSpace(in.Title), strings.TrimSpace(in.Subtitle)
	in.Kicker, in.Title, in.Subtitle = heroText(in.Kicker), heroText(in.Title), heroText(in.Subtitle)
	valid := validHeroInput(in)
	const path, kind = "/admin/home/hero", "collection.hero.configure"
	resolve := func(tx *command.Tx, _ string) error {
		row, err := heroRow(tx.DB(), false)
		out = heroProjection(row, true)
		return err
	}
	var prepared entity.CommunityBannerAssetImage
	var preparationError error
	if valid && in.Mode == "custom" {
		err = s.adminCommand(ctx, token, key, rid, "PUT", path, kind, adminauth.ManageHomeBanners, request,
			func(*command.Tx) (string, error) { return "", command.ErrPreparationRequired }, resolve)
		if !errors.Is(err, command.ErrPreparationRequired) {
			return out, err
		}
		prepared, preparationError = s.prepareAsset(ctx, s.db.WithContext(ctx), in.ImageAssetID)
	}
	err = s.adminCommand(ctx, token, key, rid, "PUT", path, kind, adminauth.ManageHomeBanners, request,
		func(tx *command.Tx) (string, error) {
			if !valid {
				return "", command.ErrInvalid
			}
			db := tx.DB()
			var image *string
			if in.Mode == "custom" {
				if err := confirmAsset(db, in.ImageAssetID, prepared, preparationError); err != nil {
					return "", err
				}
				image = &in.ImageAssetID
			}
			row, err := heroRow(db, true)
			if err != nil {
				return "", err
			}
			if row.Version != in.ExpectedVersion {
				return "", command.ErrVersionConflict
			}
			before := row
			row.ImageAssetID, row.Version = image, row.Version+1
			row.Kicker, row.Title, row.Subtitle = in.Kicker, in.Title, in.Subtitle
			crop := defaultHeroCrop()
			if in.Crop != nil {
				crop = *in.Crop
			}
			row.CropX, row.CropY, row.CropScale = crop.X, crop.Y, crop.Scale
			if err = db.Save(&row).Error; err != nil {
				return "", err
			}
			return row.ID, configurationAudit(tx, "hero", row.ID, before, row)
		}, resolve)
	return
}
