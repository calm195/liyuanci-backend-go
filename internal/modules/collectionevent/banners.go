package collectionevent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
)

// Target 是一个轮播项目的类型化跳转目标。
type Target struct {
	Kind       string `json:"kind"`
	EventID    string `json:"event_id,omitempty"`
	ArticleURL string `json:"article_url,omitempty"`
	OriginalID string `json:"original_id,omitempty"`
}

// BannerInput 管理端提交完整目标和素材。
type BannerInput struct {
	Title                       string `json:"title"`
	ImageAssetID                string `json:"image_asset_id"`
	Target                      Target `json:"target"`
	Position                    int    `json:"position"`
	Online                      bool   `json:"online"`
	ProfileEligibilityConfirmed bool   `json:"profile_eligibility_confirmed,omitempty"`
	ExpectedVersion             int64  `json:"expected_version,omitempty"`
}

// Banner 是公开及运营端共用的轮播项目。
type Banner struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	ImageAssetID string `json:"image_asset_id"`
	ImageURL     string `json:"image_url"`
	PreviewURL   string `json:"preview_url,omitempty"`
	Target       Target `json:"target"`
	Position     int    `json:"position"`
	Online       bool   `json:"online"`
	Version      int64  `json:"version"`
}

func (t Target) value() string {
	switch t.Kind {
	case "event":
		if t.ArticleURL == "" && t.OriginalID == "" && validID(t.EventID) {
			return t.EventID
		}
	case "article":
		article := trimArticleURL(t.ArticleURL)
		if t.EventID == "" && t.OriginalID == "" && articleAllowed(article) {
			return article
		}
	case "profile":
		if t.EventID == "" && t.ArticleURL == "" && originalID.MatchString(t.OriginalID) {
			return t.OriginalID
		}
	}
	return ""
}

func bannerProjection(row entity.CommunityHomeBanner, admin bool) Banner {
	target := Target{Kind: row.Kind}
	switch row.Kind {
	case "event":
		target.EventID = row.TargetValue
	case "article":
		target.ArticleURL = row.TargetValue
	case "profile":
		target.OriginalID = row.TargetValue
	}
	out := Banner{
		ID: row.ID, Title: row.Title, ImageAssetID: row.ImageAssetID, ImageURL: publicImageURL(row.ImageAssetID),
		Target: target, Position: row.Position, Online: row.Online, Version: row.Version,
	}
	if admin {
		out.PreviewURL = previewImageURL(row.ImageAssetID)
	}
	return out
}

func bannerRow(db *gorm.DB, id string, lock bool) (row entity.CommunityHomeBanner, err error) {
	if !validID(id) {
		return row, command.ErrNotFound
	}
	q := db.Where("id=? AND NOT deleted", id)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err = dbError(q.Take(&row).Error)
	return row, err
}

func publicBanner(db *gorm.DB, row entity.CommunityHomeBanner) (Banner, error) {
	out := bannerProjection(row, false)
	if !row.Online || row.Deleted || out.Target.value() == "" {
		return Banner{}, command.ErrNotFound
	}
	if row.Kind == "event" {
		if _, err := eventRow(db, row.TargetValue, true, false); err != nil {
			return Banner{}, err
		}
	}
	return out, nil
}

// PublicBanner 检查旧首页上的点击目标仍可用。
func (s *Service) PublicBanner(ctx context.Context, id string) (Banner, error) {
	db := s.db.WithContext(ctx)
	row, err := bannerRow(db, id, false)
	if err != nil {
		return Banner{}, err
	}
	out, err := publicBanner(db, row)
	if err != nil {
		return Banner{}, err
	}
	_, err = s.prepareAsset(ctx, db, row.ImageAssetID)
	if errors.Is(err, command.ErrBannerImageInvalid) {
		err = command.ErrNotFound
	}
	return out, err
}

// Banners 返回首页当前可访问的动态轮播，或者后台所有运营项。
func (s *Service) Banners(ctx context.Context, token string, admin bool) (out Page[Banner], err error) {
	read := func(db *gorm.DB, _ command.Actor) error {
		var rows []entity.CommunityHomeBanner
		q := db.Where("NOT deleted").Order("position,id")
		if !admin {
			q = q.Where("online")
		}
		if err := q.Find(&rows).Error; err != nil {
			return err
		}
		out.Items = make([]Banner, 0, len(rows))
		for _, row := range rows {
			if admin {
				out.Items = append(out.Items, bannerProjection(row, true))
				continue
			}
			item, err := publicBanner(db, row)
			if errors.Is(err, command.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			out.Items = append(out.Items, item)
		}
		return nil
	}
	if admin {
		err = s.admin(ctx, token, adminauth.ManageHomeBanners, read)
	} else {
		db := s.db.WithContext(ctx)
		err = read(db, command.Actor{})
		if err == nil {
			out.Items = s.displayableBanners(ctx, db, out.Items)
			err = ctx.Err()
		}
	}
	return out, err
}

// 同一版本在一次列表读取中只检查一次，并限制同时读取的私有对象数量。
func (s *Service) displayableBanners(ctx context.Context, db *gorm.DB, items []Banner) []Banner {
	availability := make(map[string]*bool, len(items))
	var checks sync.WaitGroup
	slots := make(chan struct{}, 4)
enqueue:
	for _, item := range items {
		if _, checked := availability[item.ImageAssetID]; checked {
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			break enqueue
		}
		status := new(bool)
		availability[item.ImageAssetID] = status
		checks.Go(func() {
			defer func() { <-slots }()
			// 每项出队后才开始计时，前面的慢图不会扣掉正常图的预算。
			itemCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			_, err := s.prepareAsset(itemCtx, db.WithContext(itemCtx), item.ImageAssetID)
			*status = err == nil
		})
	}
	checks.Wait()
	visible := items[:0]
	for _, item := range items {
		if status := availability[item.ImageAssetID]; status != nil && *status {
			visible = append(visible, item)
		}
	}
	return visible
}

// SaveBanner 串行更新运营项、乐观版本和配置审计。
func (s *Service) SaveBanner(ctx context.Context, token, key, rid, id string, in BannerInput) (out Banner, err error) {
	in.Title = strings.TrimSpace(in.Title)
	value := in.Target.value()
	if !imageID(in.ImageAssetID) || !validText(in.Title) || value == "" || in.Position < 0 || in.Position > 2147483647 {
		return out, command.ErrInvalid
	}
	method, path := "POST", "/admin/home/banners"
	if id != "" {
		if !validID(id) || in.ExpectedVersion < 1 {
			return out, command.ErrInvalid
		}
		method, path = "PATCH", path+"/"+id
	}
	const kind = "collection.banner.configure"
	resolve := func(tx *command.Tx, ref string) error {
		row, err := bannerRow(tx.DB(), ref, false)
		if err == nil {
			out = bannerProjection(row, true)
		}
		return err
	}
	err = s.adminCommand(ctx, token, key, rid, method, path, kind, adminauth.ManageHomeBanners, in,
		func(*command.Tx) (string, error) { return "", command.ErrPreparationRequired }, resolve)
	if !errors.Is(err, command.ErrPreparationRequired) {
		return out, err
	}
	db := s.db.WithContext(ctx)
	var image entity.CommunityBannerAssetImage
	var imageErr error
	// 同一图片只下线时可跳过坏图。事务中的版本检查防止对旧状态作决定。
	if id == "" || in.Online {
		image, imageErr = s.prepareAsset(ctx, db, in.ImageAssetID)
	} else {
		previous, previousErr := bannerRow(db, id, false)
		if previousErr == nil && previous.ImageAssetID != in.ImageAssetID {
			image, imageErr = s.prepareAsset(ctx, db, in.ImageAssetID)
		}
	}
	err = s.adminCommand(ctx, token, key, rid, method, path, kind, adminauth.ManageHomeBanners, in,
		func(tx *command.Tx) (string, error) {
			db := tx.DB()
			needImage := id == "" || in.Online
			if id != "" {
				old, err := bannerRow(db, id, false)
				if err != nil {
					return "", err
				}
				if old.Version != in.ExpectedVersion {
					return "", command.ErrVersionConflict
				}
				needImage = needImage || old.ImageAssetID != in.ImageAssetID
			}
			if needImage {
				if err := confirmAsset(db, in.ImageAssetID, image, imageErr); err != nil {
					return "", err
				}
			}
			if in.Target.Kind == "profile" && in.Online && !in.ProfileEligibilityConfirmed {
				return "", command.ErrInvalid
			}
			if in.Target.Kind == "event" && in.Online {
				if _, err := eventRow(db, value, true, true); err != nil {
					return "", err
				}
			}
			row := entity.CommunityHomeBanner{
				ID: uuid.NewString(), Version: 1, Title: in.Title, ImageAssetID: in.ImageAssetID,
				Kind: in.Target.Kind, TargetValue: value, Position: in.Position, Online: in.Online,
			}
			var before *entity.CommunityHomeBanner
			if id != "" {
				old, err := bannerRow(db, id, true)
				if err != nil {
					return "", err
				}
				if old.Version != in.ExpectedVersion {
					return "", command.ErrVersionConflict
				}
				before = &old
				row.ID, row.Version = id, old.Version+1
				if err := db.Model(&entity.CommunityHomeBanner{}).Where("id=?", id).Select("*").Omit("id").Updates(&row).Error; err != nil {
					return "", err
				}
			} else if err := db.Create(&row).Error; err != nil {
				return "", err
			}
			after := struct {
				entity.CommunityHomeBanner
				ProfileEligibilityConfirmed bool `json:"profile_eligibility_confirmed,omitempty"`
			}{row, in.Target.Kind == "profile" && in.Online && in.ProfileEligibilityConfirmed}
			return row.ID, configurationAudit(tx, "banner", row.ID, before, after)
		}, resolve)
	return out, err
}

// DeleteBanner 移除已下线的轮播项，保留配置审计和原请求回执。
func (s *Service) DeleteBanner(ctx context.Context, token, key, rid, id string, in DeleteInput) (out Deleted, err error) {
	if !validID(id) || in.ExpectedVersion < 1 {
		return out, command.ErrInvalid
	}
	err = s.adminCommand(ctx, token, key, rid, "DELETE", "/admin/home/banners/"+id,
		"collection.banner.delete", adminauth.ManageHomeBanners, in,
		func(tx *command.Tx) (string, error) {
			db := tx.DB()
			row, err := bannerRow(db, id, true)
			if err != nil {
				return "", err
			}
			if row.Version != in.ExpectedVersion {
				return "", command.ErrVersionConflict
			}
			if row.Online {
				return "", adminauth.ErrConflict
			}
			before := row
			row.Deleted, row.Version = true, row.Version+1
			if err = db.Save(&row).Error; err != nil {
				return "", err
			}
			return id, configurationAudit(tx, "banner", id, before, row)
		}, func(tx *command.Tx, ref string) error {
			var row entity.CommunityHomeBanner
			err := dbError(tx.DB().Where("id = ? AND deleted", ref).Take(&row).Error)
			out = Deleted{ID: row.ID, Version: row.Version, Deleted: row.Deleted}
			return err
		})
	return
}
