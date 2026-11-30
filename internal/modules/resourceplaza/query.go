package resourceplaza

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// Read 执行八个固定查询操作；每页重新验证数据库主体和游标绑定。
func (s *Service) Read(ctx context.Context, token, rid, op, id string, q Query, admin bool) (out any, err error) {
	defer s.done(op, rid, time.Now(), &err)
	defer func() {
		if err != nil {
			out = nil
		}
	}()
	// 每次查询先验证当前主体；不同列表各自解析用途绑定的游标，不能跨列表复用。
	err = s.transaction(ctx, token, admin, false, func(db *gorm.DB, a actor) error {
		if op == "categories" {
			out, err = s.readCategories(ctx, db, a, op, q, admin)
			return err
		}
		if op == "category_detail" {
			c, e := category(db, id)
			if e != nil {
				return e
			}
			out = catProjection(c, true)
			return nil
		}
		if op == "list" {
			out, err = s.readMaterials(ctx, db, a, op, q, admin)
			return err
		}
		r, e := material(db, id, a)
		if e != nil {
			return e
		}
		if op == "download" {
			c, e := category(db, r.CategoryID)
			if e != nil || !c.Enabled {
				return command.ErrUnavailable
			}
			if r.Version != q.ExpectedVersion {
				return command.ErrVersionConflict
			}
			d, e := s.download(ctx, r)
			if e != nil {
				return e
			}
			file, link, e := s.fileDownload(db, r)
			if e != nil {
				return e
			}
			if file != nil {
				d.URL = link
			}
			copyText := d.URL
			if d.Code != nil {
				copyText += "\n提取码：" + *d.Code
			}
			out = map[string]any{
				"resource_id":     r.ID,
				"version":         r.Version,
				"download_url":    d.URL,
				"extraction_code": d.Code,
				"copy_text":       copyText,
				"file":            file,
			}
			return nil
		}
		stats, e := summaries(db, []entity.ResourceMaterial{r})
		if e != nil {
			return e
		}
		if !a.Admin {
			if e = addInteractionStats(ctx, db, []entity.ResourceMaterial{r}, stats, a.ID); e != nil {
				return e
			}
		}
		out, e = s.project(db, a, r, true, stats, nil, nil)
		return e
	})
	return
}

func resourcePage(items []any, cursor *string, paging command.PageNumber) map[string]any {
	result := map[string]any{"items": items, "next_cursor": cursor}
	if paging.Page > 0 {
		result["page"] = paging.Page
		result["page_size"] = paging.PageSize
		result["total"] = paging.Total
	}
	return result
}

// readCategories 按主体绑定游标读取分类页，学生只看启用分类。
func (s *Service) readCategories(ctx context.Context, db *gorm.DB, a actor, op string, q Query, admin bool) (out any, err error) {
	db = db.WithContext(ctx)
	after, e := s.after(a, op, q)
	if e != nil {
		return out, e
	}
	v := db.Model(&entity.ResourceCategory{})
	if !admin {
		v = v.Where("enabled")
	} else if q.Enabled != "" {
		v = v.Where("enabled=?", q.Enabled == "true")
	}
	if after.ID != "" {
		v = v.Where("(sort_order,id)>(?,?::uuid)", after.Sort, after.ID)
	}
	query, paging, e := command.NumberedPage(v, q.Page, q.Limit)
	if e != nil {
		return out, e
	}
	var rows []entity.ResourceCategory
	if e = query.Order("sort_order ASC,id ASC").Find(&rows).Error; e != nil {
		return out, e
	}
	var next *string
	if len(rows) > q.Limit {
		rows = rows[:q.Limit]
		last := rows[len(rows)-1]
		next, e = s.next(a, op, q, cursor{ID: last.ID, Sort: last.SortOrder})
		if e != nil {
			return out, e
		}
	}
	items := []any{}
	for _, c := range rows {
		items = append(items, catProjection(c, admin))
	}
	out = resourcePage(items, next, paging)
	return out, nil
}

// readMaterials 按可见性及搜索条件读取资料页，批量装配分类与反馈摘要。
func (s *Service) readMaterials(ctx context.Context, db *gorm.DB, a actor, op string, q Query, admin bool) (out any, err error) {
	db = db.WithContext(ctx)
	if e := resolveResourceEntry(db, &q); e != nil {
		return nil, e
	}
	after, e := s.after(a, op, q)
	if e != nil {
		return out, e
	}
	if q.CategoryID != "" {
		c, e := category(db, q.CategoryID)
		if errors.Is(e, command.ErrNotFound) || e == nil && !admin && !c.Enabled {
			return out, command.ErrInvalid
		}
		if e != nil {
			return out, e
		}
	}
	v := db.Model(&entity.ResourceMaterial{}).Omit("download_cipher").Where("NOT privacy_blocked")
	if !admin {
		if q.CourseID != "" && q.OfferingID != "" {
			if e = validateLearningOffering(db, q.CourseID, q.OfferingID); e != nil {
				return nil, e
			}
		}
		v = learningResourceFilters(visibleMaterial(v), q)
	}
	if q.CategoryID != "" {
		v = v.Where("category_id=?", q.CategoryID)
	}
	if q.Status != "" {
		v = v.Where("status=?", q.Status)
	}
	if q.Q != "" {
		v = v.Where(
			"strpos(translate(title,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz'),?)>0 OR strpos(translate(description,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz'),?)>0",
			Fold(q.Q),
			Fold(q.Q),
		)
	}
	if after.ID != "" {
		v = v.Where("(created_at,id)<(?,?::uuid)", after.At, after.ID)
	}
	query, paging, e := command.NumberedPage(v, q.Page, q.Limit)
	if e != nil {
		return out, e
	}
	var rows []entity.ResourceMaterial
	if e = query.Order("created_at DESC,id DESC").Find(&rows).Error; e != nil {
		return out, e
	}
	var next *string
	if len(rows) > q.Limit {
		rows = rows[:q.Limit]
		last := rows[len(rows)-1]
		next, e = s.next(a, op, q, cursor{ID: last.ID, At: last.CreatedAt})
		if e != nil {
			return out, e
		}
	}
	// 摘要与分类批量读取，随后只做页内投影，避免为每条资料重复查询关联数据。
	stats, e := summaries(db, rows)
	if e != nil {
		return out, e
	}
	if !a.Admin {
		if e = addInteractionStats(ctx, db, rows, stats, a.ID); e != nil {
			return out, e
		}
	}
	categoryIDs := []string{}
	for _, r := range rows {
		categoryIDs = append(categoryIDs, r.CategoryID)
	}
	categories := map[string]entity.ResourceCategory{}
	var categoryRows []entity.ResourceCategory
	if len(categoryIDs) > 0 {
		if e = db.Where("id IN ?", categoryIDs).Find(&categoryRows).Error; e != nil {
			return out, e
		}
	}
	for _, c := range categoryRows {
		categories[c.ID] = c
	}
	names, e := readLearningNames(db, rows)
	if e != nil {
		return nil, e
	}
	items := []any{}
	for _, r := range rows {
		p, e := s.project(db, a, r, false, stats, categories, names)
		if e != nil {
			return out, e
		}
		items = append(items, p)
	}
	out = resourcePage(items, next, paging)
	return out, nil
}

// addInteractionStats 将当前页浏览与本人收藏批量装配到已存在的摘要容器。
func addInteractionStats(ctx context.Context, db *gorm.DB, rows []entity.ResourceMaterial, stats map[string]map[string]any, actor string) error {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	values, e := contentquery.ReadStats(ctx, db, "resource", ids, actor)
	if e != nil {
		return e
	}
	for _, row := range rows {
		if stats[row.ID] == nil {
			stats[row.ID] = map[string]any{}
		}
		stats[row.ID]["view_count"] = values[row.ID].ViewCount
		stats[row.ID]["favorited"] = values[row.ID].Favorited
	}
	return nil
}
