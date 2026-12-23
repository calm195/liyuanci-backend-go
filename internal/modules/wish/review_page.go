package wish

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

const reviewBatchSize = 100

// 题面公开资格涉及内容策略、标签和版本校验。按心愿计数后仍逐愿执行原有领域判断，
// 不将未经授权的 SQL 计数直接返回，也不为计数读取任务正文。
func (s *Service) reviewSubjects(ctx context.Context, db *gorm.DB, ids []string, now time.Time) (map[string]boxMap, error) {
	unique := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	ids = unique
	page, err := PreparePublicationPage(ctx, db, ids, now)
	if err != nil {
		return nil, err
	}
	result := make(map[string]boxMap, len(ids))
	for _, id := range ids {
		a, e := s.readBoxWish(page, db, id, "", now)
		if errors.Is(e, command.ErrNotFound) {
			continue
		}
		if e != nil {
			return nil, e
		}
		result[id] = boxMap{"title": publicTitle(a.content), "wish_id": id, "event_name": a.event.Name, "opens_at": a.event.OpensAt}
	}
	return result, nil
}

type reviewGroup struct {
	ID      string
	WishID  string
	Entries int
}

// 首屏与首批分组共享一次资格查询。预选 ID 只有在所有分组均通过领域校验后才能使用。
// 任一题面失效就丢弃预选页，按排除后的完整集合重新定位，禁止在截页结果中直接删行。
func reviewWindow(db, eligible *gorm.DB, limit int) ([]reviewGroup, []boxRow, error) {
	var result []reviewGroup
	e := db.Raw(`WITH qualified AS MATERIALIZED (?)
 SELECT * FROM (
  (SELECT wish_id, NULL::uuid AS id, count(*) AS entries FROM qualified GROUP BY wish_id ORDER BY wish_id LIMIT ?)
  UNION ALL
  (SELECT wish_id,id,0 AS entries FROM qualified ORDER BY created_at DESC,id LIMIT ?)
 ) s ORDER BY wish_id`, eligible.Select("id,wish_id,created_at"), reviewBatchSize, limit).Scan(&result).Error
	if e != nil {
		return nil, nil, e
	}
	var groups []reviewGroup
	var page []boxRow
	for _, row := range result {
		if row.Entries > 0 {
			groups = append(groups, row)
		} else {
			page = append(page, boxRow{ID: row.ID, WishID: row.WishID})
		}
	}
	return groups, page, nil
}

// 首批之后只执行一次剩余分组。游标绑定当前只读流程的事务，每批 FETCH
// 读完就释放结果集，后续资格复核可继续使用同一连接，提交或回滚时自动关闭。
func reviewGroups(db, eligible *gorm.DB, after string, opened *bool) ([]reviewGroup, error) {
	var groups []reviewGroup
	if !*opened {
		q := eligible.Select("wish_id,count(*) AS entries").Group("wish_id").Order("wish_id")
		if after == "" {
			err := q.Limit(reviewBatchSize).Scan(&groups).Error
			return groups, err
		}
		if err := db.Exec("DECLARE review_groups NO SCROLL CURSOR FOR ?", q.Where("wish_id>?", after)).Error; err != nil {
			return nil, err
		}
		*opened = true
	}
	err := db.Raw("FETCH FORWARD 100 FROM review_groups").Scan(&groups).Error
	return groups, err
}

func (s *Service) reviewPage(ctx context.Context, db, eligible *gorm.DB, r BoxRequest, now time.Time) ([]string, map[string]boxMap, int, error) {
	var denied []string
	var meta map[string]boxMap
	total := 0
	after := ""
	opened := false
	var rows []boxRow
	for {
		var groups []reviewGroup
		var err error
		if !r.CountOnly && r.Page == 1 && after == "" {
			groups, rows, err = reviewWindow(db, eligible, r.Size)
		} else {
			groups, err = reviewGroups(db, eligible, after, &opened)
		}
		if err != nil {
			return nil, nil, 0, err
		}
		if len(groups) == 0 {
			break
		}
		ids := make([]string, 0, len(groups))
		for _, g := range groups {
			ids = append(ids, g.WishID)
		}
		subjects, err := s.reviewSubjects(ctx, db, ids, now)
		if err != nil {
			return nil, nil, 0, err
		}
		for _, g := range groups {
			if subjects[g.WishID] != nil {
				total += g.Entries
			} else if len(denied) <= reviewBatchSize {
				denied = append(denied, g.WishID)
			}
		}
		if after == "" && len(groups) < reviewBatchSize {
			meta = subjects
		}
		if len(groups) < reviewBatchSize {
			break
		}
		after = groups[len(groups)-1].WishID
	}
	offset := (r.Page - 1) * r.Size
	if r.CountOnly || offset >= total {
		return nil, nil, total, nil
	}
	// 大量失效时避免构造无限增长的 NOT IN 列表。
	if len(denied) > reviewBatchSize {
		ids, page, err := s.filteredReviewPage(ctx, db, eligible, offset, r.Size, now)
		return ids, page, total, err
	}
	if len(denied) > 0 || len(rows) == 0 {
		rows = nil
		q := eligible.Select("id,wish_id")
		if len(denied) > 0 {
			q = q.Where("wish_id NOT IN ?", denied)
		}

		if err := q.Order("created_at DESC,id").Offset(offset).Limit(r.Size).Find(&rows).Error; err != nil {
			return nil, nil, 0, err
		}
	}
	ids := make([]string, 0, len(rows))
	wishes := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
		wishes = append(wishes, row.WishID)
	}
	if meta == nil {
		var err error
		meta, err = s.reviewSubjects(ctx, db, wishes, now)
		if err != nil {
			return nil, nil, 0, err
		}
	}
	for _, id := range wishes {
		if meta[id] == nil {
			return nil, nil, 0, command.ErrUnavailable
		}
	}
	return ids, meta, total, nil
}

// 保持 created_at DESC、id ASC 顺序，只保存当前批和当前页。
func (s *Service) filteredReviewPage(ctx context.Context, db, eligible *gorm.DB, offset, limit int, now time.Time) ([]string, map[string]boxMap, error) {
	// 在同一事务只排序一次，避免大量失效题面时每次补位都重新执行整个资格查询。
	q := eligible.Select("id,wish_id").Order("created_at DESC,id")
	if err := db.Exec("DECLARE review_entries NO SCROLL CURSOR FOR ?", q).Error; err != nil {
		return nil, nil, err
	}
	var ids []string
	meta := map[string]boxMap{}
	for {
		var rows []boxRow
		if err := db.Raw("FETCH FORWARD 100 FROM review_entries").Scan(&rows).Error; err != nil {
			return nil, nil, err
		}
		wishes := make([]string, 0, len(rows))
		for _, row := range rows {
			wishes = append(wishes, row.WishID)
		}
		subjects, err := s.reviewSubjects(ctx, db, wishes, now)
		if err != nil {
			return nil, nil, err
		}
		for _, row := range rows {
			if subjects[row.WishID] == nil {
				continue
			}
			if offset > 0 {
				offset--
				continue
			}
			ids = append(ids, row.ID)
			meta[row.WishID] = subjects[row.WishID]
			if len(ids) == limit {
				return ids, meta, nil
			}
		}
		if len(rows) < reviewBatchSize {
			return ids, meta, nil
		}
	}
}
