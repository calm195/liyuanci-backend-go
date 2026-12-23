package wish

import (
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// boxProgress 只用于已通过公开资格复核的心愿。未开启时完成数不进入响应。
type boxProgress struct {
	TaskCount, CompletedCount int
	CardKinds                 []string
}

// countedBoxTasks 与可见楼层共享作者资格。提前通过的旧卡可计数，正文可见时刻保持原值。
func countedBoxTasks(db *gorm.DB, ids []string, actor string, now time.Time) *gorm.DB {
	return boxAudience(db, actor, now).Where("wish_id IN ? AND type='task' AND status='approved'", ids).
		Where(`EXISTS (SELECT 1 FROM public.wishes w JOIN public.task_box_events e ON e.id=w.task_box_event_id
		WHERE w.id=task_box_entries.wish_id AND ((e.opens_at>? AND task_box_entries.visible_from=e.opens_at)
		OR (e.opens_at<=? AND task_box_entries.visible_from<=?)))`, now, now, now)
}

// boxProgressFor 按当前页心愿批量统计，完成反馈按根楼及正文代次配对，避免回复行使合计倍增。
func boxProgressFor(ctx context.Context, db *gorm.DB, ids []string, actor string, now time.Time) (map[string]boxProgress, error) {
	out := make(map[string]boxProgress, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	for _, id := range ids {
		out[id] = boxProgress{CardKinds: []string{}}
	}
	roots := countedBoxTasks(db, ids, actor, now).Select("id,revision,wish_id,kind,visible_from,sealed_preview_version")
	done := boxAudience(db, actor, now).Select("parent_id,parent_version").
		Where("wish_id IN ? AND type='feedback' AND status='approved' AND visible_from<=?", ids, now)
	var rows []struct {
		WishID                    string
		TaskCount, CompletedCount int
		Kinds                     json.RawMessage
	}
	err := db.WithContext(ctx).Raw(`
	SELECT wish_id,count(*) AS task_count,
		count(*) FILTER (WHERE visible_from<=? AND (id,revision) IN (?)) AS completed_count,
		coalesce(jsonb_agg(kind ORDER BY position) FILTER (WHERE position<=5 AND sealed_preview_version=1),'[]'::jsonb) AS kinds
	FROM (SELECT r.*,row_number() OVER(PARTITION BY wish_id ORDER BY sealed_preview_version NULLS LAST,visible_from DESC,id) AS position
		FROM (?) r) t GROUP BY wish_id`, now, done, roots).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		p := boxProgress{TaskCount: row.TaskCount, CompletedCount: row.CompletedCount}
		if err = json.Unmarshal(row.Kinds, &p.CardKinds); err != nil {
			return nil, err
		}
		out[row.WishID] = p
	}
	return out, nil
}

func (p boxProgress) attach(ctx context.Context, out boxMap, opened bool) {
	out["task_count"] = p.TaskCount
	if opened {
		out["completed_count"] = p.CompletedCount
	}
	if opened || !command.TaskBoxPreviewsPaused(ctx) {
		out["card_kinds"] = p.CardKinds
	}
}

func boxAddPageProgress(ctx context.Context, db *gorm.DB, items []boxMap, actor string, now time.Time) error {
	var ids []string
	for _, item := range items {
		if item["status"] == "published" {
			ids = append(ids, item["wish_id"].(string))
		}
	}
	counts, err := boxProgressFor(ctx, db, ids, actor, now)
	if err != nil {
		return err
	}
	for _, item := range items {
		if p, ok := counts[item["wish_id"].(string)]; ok {
			p.attach(ctx, item, !now.Before(item["opens_at"].(time.Time)))
		}
	}
	return nil
}

func boxAddProgress(ctx context.Context, db *gorm.DB, items []PublicContent, actor string, now time.Time) error {
	var ids []string
	for _, item := range items {
		if item.TaskBoxOpensAt != nil && item.ContentVersion > 0 {
			ids = append(ids, item.ID)
		}
	}
	counts, err := boxProgressFor(ctx, db, ids, actor, now)
	if err != nil {
		return err
	}
	for i := range items {
		item := &items[i]
		if p, ok := counts[item.ID]; ok {
			item.TaskCount = &p.TaskCount
			opened := !now.Before(*item.TaskBoxOpensAt)
			if opened {
				item.CompletedCount = &p.CompletedCount
			}
			if opened || !command.TaskBoxPreviewsPaused(ctx) {
				item.CardKinds = &p.CardKinds
			}
		}
	}
	return nil
}

// sealedCards 先取本次可见集合的轻量版本，只解密当前页新卡。旧卡不提供逐条定位。
func (s *Service) sealedCards(ctx context.Context, db *gorm.DB, r BoxRequest, a aggregate, actor string, now time.Time, out boxMap) error {
	base := countedBoxTasks(db, []string{a.row.ID}, actor, now)
	if command.TaskBoxPreviewsPaused(ctx) {
		var count int64
		if err := base.Count(&count).Error; err != nil {
			return err
		}
		out["task_count"] = count
		return nil
	}
	// 旧卡仅参与总数。仅对可预告集合求指纹，避免泄露旧卡作者的隐藏状态变化。
	var mark struct {
		Total, Preview int
		Fingerprint    []byte
	}
	keys := base.Session(&gorm.Session{}).Select("id,author_id,revision,sealed_preview_version")
	err := db.Raw(`
		SELECT count(*) AS total,count(*) FILTER(WHERE t.sealed_preview_version=1) AS preview,
			sha256(convert_to(coalesce(string_agg(t.id::text||':'||t.revision::text||':'||a.hide_identity_tags::text,
				',' ORDER BY t.id) FILTER (WHERE t.sealed_preview_version=1),''),'UTF8')) AS fingerprint
		FROM (?) AS t JOIN public.accounts a ON a.id=t.author_id`, keys).Scan(&mark).Error
	if err != nil {
		return err
	}
	version := s.commentDigest([]any{"sealed", a.row.ID, actor, r.Size, mark})
	if r.ListVersion != "" && r.ListVersion != version {
		return command.ErrVersionConflict
	}
	start := (r.Page - 1) * r.Size
	var rows []boxRow
	if start < mark.Preview {
		err = base.Where("sealed_preview_version=1").Order("visible_from DESC,id").Offset(start).Limit(r.Size).Find(&rows).Error
		if err != nil {
			return err
		}
	}
	labels, err := s.boxLabels(ctx, db, rows, now)
	if err != nil {
		return err
	}
	cards := make([]boxMap, 0, len(rows))
	for _, row := range rows {
		p, err := s.boxDecode(ctx, row)
		if err != nil {
			return err
		}
		cards = append(cards, boxMap{"kind": row.Kind, "label": labels.label(row, p)})
	}
	out["sealed_cards"] = cards
	out["list_version"] = version
	out["has_more"] = start+len(rows) < mark.Preview
	out["task_count"] = mark.Total
	out["legacy_sealed_count"] = mark.Total - mark.Preview
	return nil
}

func boxReadReceipt(ctx context.Context, row boxRow) boxMap {
	out := boxReceipt(row, false)
	if TaskBoxReadV2(ctx) && newCard(row) {
		out["sealed_preview_version"] = 1
	}
	return out
}
