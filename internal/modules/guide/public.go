package guide

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

var publicReadSnapshot = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}

// Author 是不暴露账号内部标识的公开署名。
type Author struct {
	Label string `json:"label"`
}

// PublicGuide 以同一公开版本返回正文、配图和互动。
type PublicGuide struct {
	ID               string       `json:"id"`
	PublicRevision   int64        `json:"public_revision"`
	Title            string       `json:"title"`
	BodyBlocks       *[]BodyBlock `json:"body_blocks,omitempty"`
	ImageIDs         *[]string    `json:"image_ids,omitempty"`
	Category         string       `json:"category"`
	Cover            *Image       `json:"cover,omitempty"`
	Images           *[]Image     `json:"images,omitempty"`
	Author           Author       `json:"author"`
	AuthorUnverified bool         `json:"author_unverified"`
	RevisionPending  *bool        `json:"revision_pending,omitempty"`
	FirstPublishedAt time.Time    `json:"first_published_at"`
	Metrics
}

func authorProjection(db *gorm.DB, id string) (author Author, unverified bool, err error) {
	var account entity.Account
	err = missing(db.Select("nickname,verification").Where("id=? AND lifecycle='active'", id).Take(&account).Error)
	return Author{Label: account.Nickname}, account.Verification != "verified", err
}

func (s *Service) publicProjection(ctx context.Context, db *gorm.DB, row entity.CommunityGuide, reader string, full bool) (out PublicGuide, err error) {
	if row.PublicAttempt == nil || row.FirstPublishedAt == nil || row.Hidden || row.Status == "deleted" {
		return out, command.ErrNotFound
	}
	snapshot, err := attemptRow(db, *row.PublicAttempt, false)
	if err != nil {
		return out, err
	}
	if snapshot.Status != "approved" || snapshot.GuideID != row.ID {
		return out, command.ErrNotFound
	}
	out.ID, out.PublicRevision, out.Title, out.Category = row.ID, snapshot.Revision, snapshot.Title, snapshot.Category
	out.FirstPublishedAt = row.FirstPublishedAt.UTC()
	// 旧客户端依赖布尔字段，但读者无权获知另一个版本的送审进度。
	if !command.CommentExperience(ctx) {
		out.RevisionPending = new(false)
	}
	out.Author, out.AuthorUnverified, err = authorProjection(db, row.OwnerID)
	if err != nil {
		return out, err
	}
	ids := snapshot.ImageIDs
	if !full && len(ids) > 1 {
		ids = ids[:1]
	}
	available, err := guideImageAvailability(db, row.OwnerID, ids, false)
	if err != nil {
		return out, err
	}
	images := imageProjections(ids, available, "?guide_id="+row.ID)
	if len(images) != 0 && images[0].ID == ids[0] {
		out.Cover = &images[0]
	}
	if full {
		doc, err := parseGuideBody(snapshot.Body, snapshot.ImageIDs)
		if err != nil {
			return out, err
		}
		out.BodyBlocks, out.ImageIDs, out.Images = &doc.blocks, &snapshot.ImageIDs, &images
	}
	out.Metrics, err = s.metrics(ctx, db, row.ID, reader, true)
	return out, err
}

// PublicGuide 读取当前公开版本，统一隐藏、删除及未公开的对外错误。
func (s *Service) PublicGuide(ctx context.Context, token, rid, id string) (out PublicGuide, err error) {
	reader, err := s.readActor(ctx, token, rid)
	if err != nil {
		return out, err
	}
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		row, err := guideRow(db, id, "", true, false)
		if err != nil {
			return err
		}
		out, err = s.publicProjection(ctx, db, row, reader, true)
		return err
	}, publicReadSnapshot)
	return
}

// PublicGuides 按已审标题和分类筛选攻略，仍按首次公开时间分页。
func (s *Service) PublicGuides(ctx context.Context, token, rid, category, keyword, next string, limit int) (out Page[PublicGuide], err error) {
	keyword = strings.ToLower(strings.TrimSpace(keyword))
	if (category != "" && !validCategory(category)) ||
		(keyword != "" && (!validText(keyword) || utf8.RuneCountInString(keyword) > 160)) ||
		limit < 1 || limit > 50 {
		return out, command.ErrInvalid
	}
	reader, err := s.readActor(ctx, token, rid)
	if err != nil {
		return out, err
	}
	scope := "public:" + category
	if keyword != "" {
		scope += ":" + keyword
	}
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		q := liveGuides(db).Select("community_guides.*").
			Joins("JOIN public.community_guide_attempts t ON t.id=community_guides.public_attempt AND t.status='approved'").
			Where("NOT community_guides.hidden")
		if category != "" {
			q = q.Where("t.category=?", category)
		}
		if keyword != "" {
			q = q.Where("strpos(lower(t.title), ?) > 0", keyword)
		}
		if next != "" {
			point, err := s.decodeCursor(next, scope)
			if err != nil {
				return err
			}
			q = applyCursor(q, point, "community_guides.first_published_at", "community_guides.id")
		}
		var rows []entity.CommunityGuide
		if err := q.Order("community_guides.first_published_at DESC,community_guides.id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) > limit {
			rows = rows[:limit]
			last := rows[len(rows)-1]
			out.NextCursor = s.encodeCursor(cursor{Scope: scope, At: *last.FirstPublishedAt, ID: last.ID})
		}
		out.Items = make([]PublicGuide, 0, len(rows))
		for _, row := range rows {
			item, err := s.publicProjection(ctx, db, row, reader, false)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, item)
		}
		return nil
	}, publicReadSnapshot)
	return
}

// Recommendations 投影与运营排序同源的公开首页推荐。
func (s *Service) Recommendations(ctx context.Context, token, rid string) (out Page[PublicGuide], err error) {
	reader, err := s.readActor(ctx, token, rid)
	if err != nil {
		return out, err
	}
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		ordered, err := s.RecommendedIDsFromDB(ctx, db)
		if err != nil {
			return err
		}
		out.Items = make([]PublicGuide, 0, len(ordered))
		for _, id := range ordered {
			row, err := guideRow(db, id, "", true, false)
			if errors.Is(err, command.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			item, err := s.publicProjection(ctx, db, row, reader, false)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, item)
		}
		return nil
	}, publicReadSnapshot)
	return
}

// ShareRevision 与公开阅读共用投影，确保取码与分享开关读取同一事务快照。
func (s *Service) ShareRevision(ctx context.Context, db *gorm.DB, id, reader string) (int64, error) {
	row, err := guideRow(db, id, "", true, false)
	if err != nil {
		return 0, err
	}
	guide, err := s.publicProjection(ctx, db, row, reader, false)
	return guide.PublicRevision, err
}
