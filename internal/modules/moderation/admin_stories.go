package moderation

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

// StorySearch 的关键词只用于匹配当前已审标题和故事正文。
type StorySearch struct {
	Keyword string `json:"keyword"`
	Page    int    `json:"page"`
	Limit   int    `json:"limit"`
}

// StorySummary 是当前可公开版本的只读摘要。
type StorySummary struct {
	WishID       string    `json:"wish_id"`
	StoryVersion int64     `json:"story_version"`
	PublishedAt  time.Time `json:"published_at"`
	WishTitle    string    `json:"wish_title"`
	Excerpt      string    `json:"excerpt"`
}

// StoryPage 只统计通过完整可见性检查的条目。
type StoryPage struct {
	Page     int            `json:"page"`
	PageSize int            `json:"page_size"`
	Total    int            `json:"total"`
	Items    []StorySummary `json:"items"`
}

// StoryDetail 只含原心愿及故事的审核后投影。
type StoryDetail struct {
	StorySummary
	Original *AdminPublicationText `json:"original"`
	Story    *AdminPublicationText `json:"story"`
}

// storyCandidates 在同一快照内按公开时刻和主键稳定定位，每个心愿只取当前版本。
func storyCandidates(db *gorm.DB, keyword, id string, after *StorySummary) (rows []StorySummary, err error) {
	q := db.Table("public.wishes AS w").
		Select("w.id AS wish_id, v.story_version, v.published_at").
		Joins("JOIN public.story_versions v ON v.wish_id=w.id AND v.story_version=w.current_story_version").
		Joins("JOIN public.accounts a ON a.id=w.owner_id AND a.lifecycle='active'").
		Where("w.state='fulfilled' AND NOT w.operational_hidden AND w.draft_deleted_at IS NULL").
		Where("v.published_at IS NOT NULL AND v.withdrawn_at IS NULL AND v.moderation_status='approved'")
	if keyword != "" {
		q = q.Joins("JOIN public.wish_versions t ON t.wish_id=w.id AND t.content_version=w.current_content_version")
		q = contentquery.Match(q, "COALESCE(NULLIF(t.public_title,''),'未命名心愿')", "v.public_body", keyword)
	}
	if id != "" {
		q = q.Where("w.id=?", id)
	}
	if after != nil {
		q = q.Where("(v.published_at,w.id)<(?,?::uuid)", after.PublishedAt, after.WishID)
	}
	err = q.Order("v.published_at DESC,w.id DESC").Limit(64).Scan(&rows).Error
	return
}

func (s *AdminContent) storyProjection(db *gorm.DB, rid string, now time.Time, row StorySummary) (StoryDetail, error) {
	ctx := wish.WithIdentityCapability(db.Statement.Context, true)
	p, err := s.publication(ctx, db, now, rid, row.WishID)
	if err != nil {
		return StoryDetail{}, err
	}
	if p.original == nil || p.story == nil {
		return StoryDetail{}, command.ErrNotFound
	}
	row.WishTitle = p.title
	body := []rune(p.story.Body)
	row.Excerpt = string(body[:min(len(body), 100)])
	return StoryDetail{StorySummary: row, Original: p.original, Story: p.story}, nil
}

// SearchStories 逐批复用原文与故事的审核、隐私、身份及限制校验后再计数和分页。
func (s *AdminContent) SearchStories(ctx context.Context, token, rid string, in StorySearch) (out StoryPage, err error) {
	defer s.review.done("admin_content.stories.search", rid, time.Now(), &err)
	in.Keyword = strings.TrimSpace(in.Keyword)
	if s.wishes == nil || in.Page < 1 || in.Page > 1000000 || in.Limit < 1 || in.Limit > 50 || utf8.RuneCountInString(in.Keyword) > 100 || strings.ContainsRune(in.Keyword, 0) {
		return out, command.ErrInvalid
	}
	start := (in.Page - 1) * in.Limit
	result := StoryPage{Page: in.Page, PageSize: in.Limit, Items: []StorySummary{}}
	err = s.review.transaction(ctx, func(db *gorm.DB) error {
		if _, e := s.review.authorize(db.Statement.Context, db, token, command.Discovery{}); e != nil {
			return e
		}
		now := time.Now().UTC()
		var after *StorySummary
		for {
			rows, e := storyCandidates(db, in.Keyword, "", after)
			if e != nil {
				return e
			}
			for _, row := range rows {
				detail, e := s.storyProjection(db, rid, now, row)
				if errors.Is(e, command.ErrNotFound) {
					continue
				}
				if e != nil {
					return e
				}
				if result.Total >= start && len(result.Items) < in.Limit {
					result.Items = append(result.Items, detail.StorySummary)
				}
				result.Total++
			}
			if len(rows) < 64 {
				return nil
			}
			after = &rows[len(rows)-1]
		}
	})
	if err != nil {
		return StoryPage{}, err
	}
	return result, nil
}

// ReadStory 优先复核可见性，仅仍可公开的版本变化才返回冲突。
func (s *AdminContent) ReadStory(ctx context.Context, token, rid, id string, version int64) (out StoryDetail, err error) {
	defer s.review.done("admin_content.stories.read", rid, time.Now(), &err)
	if s.wishes == nil || !validID(id) || version <= 0 {
		return out, command.ErrInvalid
	}
	var detail StoryDetail
	err = s.review.transaction(ctx, func(db *gorm.DB) error {
		if _, e := s.review.authorize(db.Statement.Context, db, token, command.Discovery{}); e != nil {
			return e
		}
		rows, e := storyCandidates(db, "", id, nil)
		if e != nil {
			return e
		}
		if len(rows) == 0 {
			return command.ErrNotFound
		}
		detail, e = s.storyProjection(db, rid, time.Now().UTC(), rows[0])
		if e != nil {
			return e
		}
		if detail.StoryVersion != version {
			return command.ErrVersionConflict
		}
		return nil
	})
	if err != nil {
		return StoryDetail{}, err
	}
	return detail, nil
}
