package collectionevent

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
)

// EventInput 是当前活动渠道和时间段的完整配置。
type EventInput struct {
	Title           string    `json:"title"`
	Intro           string    `json:"intro"`
	Mode            string    `json:"mode"`
	OpensAt         time.Time `json:"opens_at"`
	ClosesAt        time.Time `json:"closes_at"`
	ExternalURL     string    `json:"external_url,omitempty"`
	Published       bool      `json:"published"`
	ExpectedVersion int64     `json:"expected_version,omitempty"`
}

// Event 提供当前渠道和由服务端计算的收件状态。
type Event struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Intro       string    `json:"intro"`
	Mode        string    `json:"mode"`
	OpensAt     time.Time `json:"opens_at"`
	ClosesAt    time.Time `json:"closes_at"`
	ExternalURL string    `json:"external_url,omitempty"`
	Published   bool      `json:"published"`
	Version     int64     `json:"version"`
	Phase       string    `json:"phase"`
	CanSubmit   bool      `json:"can_submit"`
}

func eventRow(db *gorm.DB, id string, public, lock bool) (row entity.CollectionEvent, err error) {
	if !validID(id) {
		return row, command.ErrNotFound
	}
	q := db.Where("id=?", id)
	if public {
		q = q.Where("published AND NOT deleted")
	}
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err = dbError(q.Take(&row).Error)
	return row, err
}

func (s *Service) eventProjection(row entity.CollectionEvent, now time.Time, admin bool) Event {
	out := Event{
		ID: row.ID, Title: row.Title, Intro: row.Intro, Mode: row.Mode,
		OpensAt: row.OpensAt.UTC(), ClosesAt: row.ClosesAt.UTC(),
		Published: row.Published, Version: row.Version, Phase: "unavailable",
	}
	switch {
	case row.Deleted || !row.Published:
	case now.Before(row.OpensAt):
		out.Phase = "upcoming"
	case !now.Before(row.ClosesAt):
		out.Phase = "closed"
	case row.Mode == "internal" && s.pause:
		out.Phase = "paused"
	default:
		out.Phase = "open"
	}
	out.CanSubmit = row.Mode == "internal" && out.Phase == "open"
	if row.Mode == "external" && (admin || out.Phase == "open" && s.externalAllowed(row.ExternalURL)) {
		out.ExternalURL = row.ExternalURL
	}
	if row.Mode == "external" && out.Phase == "open" && out.ExternalURL == "" {
		out.Phase = "unavailable"
	}
	return out
}

func databaseTime(db *gorm.DB) (now time.Time, err error) {
	err = db.Raw("SELECT clock_timestamp()").Scan(&now).Error
	return
}

// PublicEvent 同时用于普通详情和外部按钮点击时的实时复核。
func (s *Service) PublicEvent(ctx context.Context, id string) (Event, error) {
	db := s.db.WithContext(ctx)
	row, err := eventRow(db, id, true, false)
	if err != nil {
		return Event{}, err
	}
	now, err := databaseTime(db)
	if err != nil {
		return Event{}, err
	}
	return s.eventProjection(row, now, false), nil
}

// AdminEvents 仅让相应岗位读取配置、绑定候选或稿件处理目录。
func (s *Service) AdminEvents(ctx context.Context, token, view, next string, limit int) (out Page[Event], err error) {
	if limit < 1 || limit > 50 {
		return out, command.ErrInvalid
	}
	var permission string
	switch view {
	case "configuration":
		permission = adminauth.ManageCollectionEvents
	case "banner":
		permission = adminauth.ManageHomeBanners
	case "submissions":
	default:
		return out, command.ErrInvalid
	}
	err = s.admin(ctx, token, permission, func(db *gorm.DB, _ command.Actor) error {
		q := db.Model(&entity.CollectionEvent{})
		switch view {
		case "banner":
			q = q.Where("published AND NOT deleted")
		case "submissions":
			q = q.Where("published OR EXISTS (SELECT 1 FROM public.collection_submissions s WHERE s.event_id=collection_events.id)")
		default:
			q = q.Where("NOT deleted")
		}
		scope := "admin-events:" + view
		if next != "" {
			point, err := s.decodeCursor(next, scope)
			if err != nil {
				return err
			}
			q = q.Where("opens_at < ? OR (opens_at = ? AND id > ?)", point.At, point.At, point.ID)
		}
		var rows []entity.CollectionEvent
		if err := q.Order("opens_at DESC,id").Limit(limit + 1).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) > limit {
			rows = rows[:limit]
			last := rows[len(rows)-1]
			out.NextCursor = s.encodeCursor(cursor{Scope: scope, At: last.OpensAt, ID: last.ID})
		}
		now, err := databaseTime(db)
		if err != nil {
			return err
		}
		out.Items = make([]Event, 0, len(rows))
		for _, row := range rows {
			item := s.eventProjection(row, now, view == "configuration")
			if view != "configuration" {
				item.Intro, item.ExternalURL = "", ""
			}
			out.Items = append(out.Items, item)
		}
		return nil
	})
	return out, err
}

func configurationAudit(tx *command.Tx, kind, id string, before, after any) error {
	_, err := appendConfigurationAudit(tx, kind, id, before, after)
	return err
}

func appendConfigurationAudit(tx *command.Tx, kind, id string, before, after any) (string, error) {
	oldState, err := json.Marshal(before)
	if err != nil {
		return "", err
	}
	newState, err := json.Marshal(after)
	if err != nil {
		return "", err
	}
	row := entity.CollectionConfigurationAction{
		ID: uuid.NewString(), AdminID: tx.Actor().ID, TargetKind: kind, TargetID: id,
		Before: oldState, After: newState, ChangedAt: tx.Now(),
	}
	return row.ID, tx.DB().Create(&row).Error
}

// SaveEvent 写入当前配置与审计，和收件命令串行检查同一活动状态。
func (s *Service) SaveEvent(ctx context.Context, token, key, rid, id string, in EventInput) (out Event, err error) {
	in.Title, in.Intro = strings.TrimSpace(in.Title), strings.TrimSpace(in.Intro)
	in.ExternalURL = strings.TrimSpace(in.ExternalURL)
	if !validText(in.Title) || !validText(in.Intro) || in.OpensAt.IsZero() || !in.ClosesAt.After(in.OpensAt) {
		return out, command.ErrInvalid
	}
	switch in.Mode {
	case "external":
		if !s.externalAllowed(in.ExternalURL) {
			return out, command.ErrInvalid
		}
	case "internal", "info":
		in.ExternalURL = ""
	default:
		return out, command.ErrInvalid
	}
	method, path := "POST", "/admin/events"
	if id != "" {
		if !validID(id) || in.ExpectedVersion < 1 {
			return out, command.ErrInvalid
		}
		method, path = "PATCH", path+"/"+id
	}
	err = s.adminCommand(ctx, token, key, rid, method, path, "collection.event.configure", adminauth.ManageCollectionEvents, in,
		func(tx *command.Tx) (string, error) {
			db := tx.DB()
			row := entity.CollectionEvent{
				ID: uuid.NewString(), Version: 1, Title: in.Title, Intro: in.Intro, Mode: in.Mode,
				OpensAt: in.OpensAt, ClosesAt: in.ClosesAt, ExternalURL: in.ExternalURL, Published: in.Published,
			}
			var before *entity.CollectionEvent
			if id != "" {
				old, err := eventRow(db, id, false, true)
				if err != nil {
					return "", err
				}
				if old.Deleted {
					return "", command.ErrNotFound
				}
				if old.Version != in.ExpectedVersion {
					return "", command.ErrVersionConflict
				}
				before = &old
				row.ID, row.Version = id, old.Version+1
				if err := db.Model(&entity.CollectionEvent{}).Where("id=?", id).Select("*").Omit("id").Updates(&row).Error; err != nil {
					return "", err
				}
			} else if err := db.Create(&row).Error; err != nil {
				return "", err
			}
			return row.ID, configurationAudit(tx, "event", row.ID, before, row)
		},
		func(tx *command.Tx, ref string) error {
			row, err := eventRow(tx.DB(), ref, false, false)
			if err != nil {
				return err
			}
			if row.Deleted {
				return command.ErrNotFound
			}
			out = s.eventProjection(row, tx.Now(), true)
			return nil
		})
	return out, err
}

// DeleteEvent 停止公开和收件，保留活动历史、已有稿件与回执。
func (s *Service) DeleteEvent(ctx context.Context, token, key, rid, id string, in DeleteInput) (out Deleted, err error) {
	if !validID(id) || in.ExpectedVersion < 1 {
		return out, command.ErrInvalid
	}
	err = s.adminCommand(ctx, token, key, rid, "DELETE", "/admin/events/"+id,
		"collection.event.delete", adminauth.ManageCollectionEvents, in,
		func(tx *command.Tx) (string, error) {
			db := tx.DB()
			row, err := eventRow(db, id, false, true)
			if err != nil {
				return "", err
			}
			if row.Deleted {
				return "", command.ErrNotFound
			}
			if row.Version != in.ExpectedVersion {
				return "", command.ErrVersionConflict
			}
			before := row
			row.Deleted, row.Published, row.Version = true, false, row.Version+1
			if err := db.Save(&row).Error; err != nil {
				return "", err
			}
			return id, configurationAudit(tx, "event", id, before, row)
		},
		func(tx *command.Tx, ref string) error {
			row, err := eventRow(tx.DB(), ref, false, false)
			if err != nil {
				return err
			}
			if !row.Deleted {
				return command.ErrNotFound
			}
			out = Deleted{ID: row.ID, Version: row.Version, Deleted: true}
			return nil
		})
	return
}
