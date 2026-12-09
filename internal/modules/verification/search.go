package verification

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

// SearchInput 仅用于新的后台页码查询，历史游标维持原字段和排序。
type SearchInput struct {
	View          string `json:"view"`
	Page          int    `json:"page"`
	Limit         int    `json:"limit"`
	Name          string `json:"name"`
	StudentNumber string `json:"student_number"`
	Decision      string `json:"decision"`
	SortBy        string `json:"sort_by"`
	SortOrder     string `json:"sort_order"`
}

func (in *SearchInput) normalize() bool {
	in.Name = strings.TrimSpace(in.Name)
	in.StudentNumber = strings.TrimSpace(in.StudentNumber)
	if in.Page < 1 || in.Page > 1000000 || in.Limit < 1 || in.Limit > 50 ||
		!utf8.ValidString(in.Name) || len(in.Name) > 256 || len(in.StudentNumber) > 64 ||
		strings.ContainsFunc(in.StudentNumber, func(r rune) bool { return r < '0' || r > '9' }) {
		return false
	}
	switch in.View {
	case "pending":
		if in.Name != "" || in.StudentNumber != "" || (in.Decision != "" && in.Decision != "all") ||
			(in.SortBy != "" && in.SortBy != "created_at") || (in.SortOrder != "" && in.SortOrder != "asc") {
			return false
		}
		in.SortBy, in.SortOrder = "created_at", "asc"
	case "history":
		if in.Decision != "" && in.Decision != "all" && in.Decision != "approved" && in.Decision != "rejected" {
			return false
		}
		if in.SortBy == "" {
			in.SortBy = "reviewed_at"
		}
		if in.SortOrder == "" {
			in.SortOrder = "desc"
		}
	default:
		return false
	}
	return (in.SortBy == "created_at" || in.SortBy == "reviewed_at") &&
		(in.SortOrder == "asc" || in.SortOrder == "desc")
}

type searchMatch struct {
	account string
	item    Summary
}

func (s *Service) projectMatch(ctx context.Context, row entity.IdentityReview) (searchMatch, error) {
	m, err := s.decrypt(ctx, row)
	if err != nil {
		return searchMatch{}, err
	}
	return searchMatch{
		account: row.AccountID,
		item: Summary{
			ID: row.ID, Version: row.Version, Status: row.Status, Kind: "identity_review",
			Name: m.Name, StudentNumber: m.StudentNumber, ReviewedAt: row.ReviewedAt, CreatedAt: &row.CreatedAt,
		},
	}, nil
}

// SearchReviews 先用同一快照统计和分页，再锁定可见结果复核岗位、版本和注销屏障。
func (s *Service) SearchReviews(ctx context.Context, token, rid string, in SearchInput) (out Page, err error) {
	defer func() {
		if err != nil {
			out = Page{}
		}
	}()
	defer s.done("search", rid, time.Now(), &err)
	if !in.normalize() {
		return out, command.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Command.Timeout)
	defer cancel()
	var matches []searchMatch
	err = s.transaction(ctx, func(db *gorm.DB) error {
		if _, e := s.authorize(ctx, db, token, "admin", command.Discovery{}); e != nil {
			return e
		}
		if in.Name != "" || in.StudentNumber != "" {
			select {
			case s.fragmentSlots <- struct{}{}:
				defer func() { <-s.fragmentSlots }()
			default:
				return command.ErrUnavailable
			}
		}
		var e error
		matches, out.PageNumber, e = s.searchPage(ctx, db, in)
		return e
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}

	plan := command.Discovery{}
	for _, match := range matches {
		plan.Accounts = append(plan.Accounts, match.account)
		plan.Resources = append(plan.Resources, command.Resource{Kind: command.IdentityReview, ID: match.item.ID})
	}
	err = s.transaction(ctx, func(db *gorm.DB) error {
		actor, e := s.authorize(ctx, db, token, "admin", plan)
		if errors.Is(e, command.ErrNotFound) {
			return command.ErrVersionConflict
		}
		if e != nil {
			return e
		}
		out.Items = make([]Summary, 0, len(matches))
		for _, match := range matches {
			row, e := review(db, match.item.ID)
			if e != nil {
				return e
			}
			if row.AccountID != match.account || row.Version != match.item.Version ||
				row.Status != match.item.Status || len(row.DataCipher) == 0 {
				return command.ErrVersionConflict
			}
			if e = audit(db, actor, match.account, "identity_review.list."+in.View, "allowed"); e != nil {
				return e
			}
			out.Items = append(out.Items, match.item)
		}
		return nil
	})
	return
}

func (s *Service) searchPage(ctx context.Context, db *gorm.DB, in SearchInput) ([]searchMatch, command.PageNumber, error) {
	q := db.Model(&entity.IdentityReview{}).
		Select("identity_reviews.id,identity_reviews.version,identity_reviews.status,identity_reviews.account_id,identity_reviews.data_cipher,identity_reviews.reviewed_at,identity_reviews.created_at").
		Joins("JOIN public.accounts ON accounts.id=identity_reviews.account_id AND accounts.lifecycle='active'").
		Where("identity_reviews.data_cipher IS NOT NULL")
	switch {
	case in.View == "pending":
		q = q.Where("identity_reviews.status='pending'")
	case in.Decision == "approved" || in.Decision == "rejected":
		q = q.Where("identity_reviews.status=?", in.Decision)
	default:
		q = q.Where("identity_reviews.status IN ('approved','rejected')")
	}
	// 字段与方向来自已校验的枚举，缺失审核时间在任一方向均放末尾。
	order := "identity_reviews." + in.SortBy + " " + in.SortOrder + " NULLS LAST, identity_reviews.id ASC"
	if in.Name != "" || in.StudentNumber != "" {
		return s.searchFragments(ctx, q.Order(order), in)
	}
	bounded, paging, e := command.NumberedPage(q, in.Page, in.Limit)
	if e != nil {
		return nil, paging, e
	}
	var rows []entity.IdentityReview
	if e = bounded.Order(order).Find(&rows).Error; e != nil {
		return nil, paging, e
	}
	matches := make([]searchMatch, 0, len(rows))
	for _, row := range rows {
		m, e := s.projectMatch(ctx, row)
		if e != nil {
			return nil, paging, e
		}
		matches = append(matches, m)
	}
	return matches, paging, nil
}

func (s *Service) searchFragments(ctx context.Context, q *gorm.DB, in SearchInput) ([]searchMatch, command.PageNumber, error) {
	rows, e := q.Rows()
	if e != nil {
		return nil, command.PageNumber{}, e
	}
	defer rows.Close()
	var total int64
	size := int64(in.Limit)
	offset := int64(in.Page-1) * size
	selected := make([]searchMatch, 0, in.Limit)
	last := make([]searchMatch, 0, in.Limit)
	// 逐行检查密文，只保留目标页和最后一页。目标页超出最新范围时仍按旧页码契约收敛到末页。
	for rows.Next() {
		var row entity.IdentityReview
		if e = q.ScanRows(rows, &row); e != nil {
			return nil, command.PageNumber{}, e
		}
		m, err := s.projectMatch(ctx, row)
		if err != nil {
			return nil, command.PageNumber{}, err
		}
		if !strings.Contains(m.item.Name, in.Name) || !strings.Contains(m.item.StudentNumber, in.StudentNumber) {
			continue
		}
		if total >= offset && total < offset+size {
			selected = append(selected, m)
		}
		if total%size == 0 {
			clear(last)
			last = last[:0]
		}
		last = append(last, m)
		total++
	}
	if e = rows.Err(); e != nil {
		return nil, command.PageNumber{}, e
	}
	meta := command.PageAt(total, in.Page, in.Limit)
	if meta.Page != in.Page {
		selected = last
	}
	return selected, meta, nil
}
