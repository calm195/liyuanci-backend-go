package wish

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/publishingpolicy"
)

// boxHome 在当前会话快照内分别判定占位与可见性，不从本人列表缺项推断可以发起。
func (s *Service) boxHome(ctx context.Context, db *gorm.DB, r BoxRequest, actor string, now time.Time) (boxMap, error) {
	if !TaskBoxReadV2(ctx) {
		return nil, command.ErrClientUpgradeRequired
	}
	out := boxMap{"server_time": now, "event": nil, "can_create": false, "box": nil}
	var event boxEvent
	found := db.Where("enabled AND starts_at<=?", now).Limit(1).Find(&event)
	if found.Error != nil || found.RowsAffected == 0 {
		return out, found.Error
	}
	out["event"] = viewEvent(event, now)
	var slot entity.TaskBoxOwnerSlot
	found = db.Where("owner_id=? AND event_id=?", actor, event.ID).Limit(1).Find(&slot)
	if found.Error != nil {
		return nil, found.Error
	}
	if found.RowsAffected == 0 {
		if TaskBoxPhase(event, now) != "collecting" || command.TaskBoxWritesPaused(ctx, "owner") {
			return out, nil
		}
		var a entity.Account
		if err := db.Select("verification").Take(&a, "id=?", actor).Error; err != nil {
			return nil, err
		}
		allowed, err := publishingpolicy.Allowed(ctx, db, publishingpolicy.Wish, a.Verification)
		if err != nil || !allowed {
			return out, err
		}
		muted, banned, err := command.StudentRestrictions(ctx, db, actor, now)
		out["can_create"] = !muted && !banned
		return out, err
	}
	out["box"] = boxMap{"current_state": "unavailable"}
	// 存量多盒优先取最早仍公开可读的心愿。历史保留原编号，各盒独立统计。
	var ids []string
	if err := db.Model(&entity.Wish{}).Where("owner_id=? AND task_box_event_id=? AND state='published' AND draft_deleted_at IS NULL AND NOT operational_hidden", actor, event.ID).
		Order("COALESCE(first_published_at,published_at),id").Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	var a aggregate
	for _, candidate := range ids {
		if current, err := s.readBoxWish(ctx, db, candidate, actor, now); err == nil {
			a = current
			break
		} else if !errors.Is(err, command.ErrNotFound) {
			return nil, err
		}
	}
	if a.row.ID == "" {
		var err error
		a, err = readAggregate(ctx, db, slot.WishID, false)
		if err != nil {
			return nil, err
		}
	}
	id := a.row.ID
	if a.event == nil || a.event.ID != event.ID || a.row.OwnerID != actor || a.row.OperationalHidden || a.snapshot.Restricted || a.snapshot.PrivacyHeld || a.snapshot.State == Withdrawn {
		return out, nil
	}
	published := a.snapshot.State == Published
	if published {
		if _, err := s.publicContent(ctx, r.RID, now, a); errors.Is(err, command.ErrNotFound) {
			return out, nil
		} else if err != nil {
			return nil, err
		}
	}
	own, err := s.ownResult(ctx, db, r.RID, now, a)
	if err != nil {
		return nil, err
	}
	if own.OwnContent == nil {
		return out, nil
	}
	card := boxMap{"wish_id": id, "title": own.OwnContent.Title, "current_state": own.State, "allowed_actions": own.AllowedActions,
		"version": own.Version, "content_version": own.ContentVersion}
	if own.ReviewStage != "" {
		card["review_stage"] = own.ReviewStage
	}
	if published {
		card["title"] = publicTitle(a.content)
		counts, err := boxProgressFor(ctx, db, []string{id}, actor, now)
		if err != nil {
			return nil, err
		}
		counts[id].attach(ctx, card, !now.Before(event.OpensAt))
	}
	out["box"] = card
	return out, nil
}

// 空白字符与 strings.TrimSpace 一致。类别按 Unicode 原形精确比对，不改写历史配置。
const categorySpaces = " \t\n\v\f\r\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"

func categoryEvents(db *gorm.DB) *gorm.DB {
	return db.Model(&boxEvent{}).Select(`id,btrim(category,?) COLLATE "C" AS name`, categorySpaces)
}

// boxCategories 先按类别排序，再以当前读者身份逐批检查公开资格。只返回实际命中的类别名称。
func (s *Service) boxCategories(ctx context.Context, db *gorm.DB, r BoxRequest, actor string, now time.Time) (boxMap, error) {
	if !TaskBoxReadV2(ctx) {
		return nil, command.ErrClientUpgradeRequired
	}
	query := strings.TrimSpace(r.Query)
	if r.Query != "" && !boxText(query, 40) {
		return nil, command.ErrInvalid
	}
	scope := s.commentDigest([]any{"task_box_categories", actor, query, identitySupported(ctx)})
	after, err := s.decodeCursor(r.Cursor, scope)
	if err != nil {
		return nil, err
	}
	var next *string
	items := []boxMap{}
	var lastVisible string
	out := func() boxMap { return boxMap{"items": items, "next_cursor": next} }
	type candidate struct{ Name, ID string }
	var cursor candidate
	for {
		q := db.Table("public.wishes AS w").Joins("JOIN (?) AS e ON e.id=w.task_box_event_id", categoryEvents(db)).
			Where("w.state='published' AND w.draft_deleted_at IS NULL AND NOT w.operational_hidden AND e.name>?", after.Category)
		if query != "" {
			q = q.Where("strpos(e.name,?)>0", query)
		}
		if cursor.ID != "" {
			q = q.Where("(e.name,w.id)>(?,?::uuid)", cursor.Name, cursor.ID)
		}
		var batch []candidate
		if err = q.Select("e.name,w.id").Order("e.name,w.id").Limit(100).Scan(&batch).Error; err != nil {
			return nil, err
		}
		for _, c := range batch {
			cursor = c
			if c.Name == lastVisible {
				continue
			}
			if _, err = s.readBoxWish(ctx, db, c.ID, actor, now); errors.Is(err, command.ErrNotFound) {
				continue
			} else if err != nil {
				return nil, err
			}
			if len(items) == r.Size {
				value := s.encodeCursor(pageCursor{Scope: scope, Category: lastVisible})
				next = &value
				return out(), nil
			}
			items = append(items, boxMap{"name": c.Name})
			lastVisible = c.Name
		}
		if len(batch) < 100 {
			return out(), nil
		}
	}
}
