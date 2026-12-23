package wish

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// PublishedTaskBoxHistory 只取本人已开盒且仍公开的任务及回复。SQL 分页前检查当前根楼版本，
// 首屏截止点之后才公开的内容留到下次刷新。已撤回的任务永不返回正文。
func (s *Service) PublishedTaskBoxHistory(ctx context.Context, db *gorm.DB, w contentquery.TaskBoxHistoryWindow) ([]contentquery.TaskBoxHistoryRow, error) {
	if !TaskBoxSupported(ctx) {
		return nil, nil
	}
	if !validWishID(w.Actor) || w.Cutoff.IsZero() || w.Now.IsZero() || w.Limit < 1 || w.Limit > 51 {
		return nil, command.ErrInvalid
	}
	q := boxAudience(db.WithContext(ctx), w.Actor, w.Now).
		Select("id,wish_id,parent_id,parent_version,type,status,version,revision,created_at,payload").
		Where("author_id=? AND type IN ('task','reply') AND status='approved' AND created_at<=? AND visible_from<=?", w.Actor, w.Cutoff, w.Cutoff)
	if w.AfterID != "" {
		q = q.Where("(created_at,?::int,id)<(?,?,?::uuid)", w.Rank, w.After, w.AfterRank, w.AfterID)
	}
	var entries []boxRow
	err := db.WithContext(ctx).Raw(`
 SELECT h.* FROM (?) h
 JOIN (?) root
 ON root.wish_id=h.wish_id AND root.id=COALESCE(h.parent_id,h.id)
 AND ((h.type='task' AND root.status='approved') OR (h.type='reply' AND root.revision=h.parent_version))
 ORDER BY h.created_at DESC,h.id DESC LIMIT ?`, q, visibleTaskBoxRoots(ctx, db, w.Actor, w.Cutoff), w.Limit).Scan(&entries).Error
	if err != nil {
		return nil, err
	}
	out := make([]contentquery.TaskBoxHistoryRow, 0, len(entries))
	for _, row := range entries {
		body, err := s.boxDecode(ctx, row)
		if err != nil {
			return nil, err
		}
		taskID := row.ID
		if row.ParentID != nil {
			taskID = *row.ParentID
		}
		out = append(out, contentquery.TaskBoxHistoryRow{ID: row.ID, WishID: row.WishID, TaskID: taskID, Version: row.Version, Revision: row.Revision, CreatedAt: row.CreatedAt, Body: body.Body})
	}
	return out, nil
}

// visibleTaskBoxRoots 供历史和混合列表计数使用。撤回楼只作为仍可见回复的定位点，
// 已撤下心愿、屏蔽关系和治理限制在计数前剔除。
func visibleTaskBoxRoots(ctx context.Context, db *gorm.DB, actor string, cutoff time.Time) *gorm.DB {
	db = db.WithContext(ctx)
	roots := db.Raw("SELECT e.id,e.revision,e.wish_id,e.author_id,e.status,w.owner_id "+contentquery.TaskBoxRootScope+
		" AND e.status IN ('approved','withdrawn') AND e.visible_from<=? AND b.opens_at<=?", cutoff, cutoff)
	q := db.Table("(?) AS roots", roots)
	if actor != "" {
		q = q.Where(`NOT EXISTS(SELECT 1 FROM public.blocks bl
 WHERE (bl.owner_id IN (roots.author_id,roots.owner_id) AND bl.target_id=?)
 OR (bl.target_id IN (roots.author_id,roots.owner_id) AND bl.owner_id=?))`, actor, actor)
	}
	return q
}
