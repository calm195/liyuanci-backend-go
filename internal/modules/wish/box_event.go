package wish

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
)

// BoxRequest 保存由路由指定的操作和身份，不接受请求体覆盖。
type BoxRequest struct {
	ListVersion, Cursor                                   string
	CountOnly                                             bool
	Op, ID, Token, Key, RID, Path, Method                 string
	Page, Size                                            int
	Query, Phase, Status, Type, Role, EventID, Completion string
}

// BoxInput 为写操作的白名单字段，各路由单独限定。
type BoxInput struct {
	CommentInput
	Name         string    `json:"name"`
	Description  string    `json:"description"`
	StartsAt     time.Time `json:"starts_at"`
	OpensAt      time.Time `json:"opens_at"`
	Category     string    `json:"category"`
	Tag          string    `json:"tag"`
	Kinds        []string  `json:"kinds"`
	Enabled      *bool     `json:"enabled"`
	EventVersion int64     `json:"expected_task_box_event_version"`
	Images       []string  `json:"image_ids"`
	Decision     string    `json:"decision"`
	Reason       string    `json:"reason"`
	Key          string    `json:"key"`
	WishID       string    `json:"wish_id"`
	Data         []byte    `json:"-"`
	Media        string    `json:"-"`
	// 仅新操作序列化扩展字段，保留原命令的幂等摘要。
	SealedPreviewVersion *int  `json:"sealed_preview_version,omitempty"`
	ExpectedRevision     int64 `json:"expected_revision,omitempty"`
}
type boxMap = map[string]any
type boxRow = entity.TaskBoxEntry
type boxEvent = entity.TaskBoxEvent

type boxEventView struct {
	boxEvent
	Phase      string    `json:"phase"`
	ServerTime time.Time `json:"server_time"`
}

func viewEvent(e boxEvent, now time.Time) boxEventView {
	return boxEventView{e, TaskBoxPhase(e, now), now}
}

func boxError(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return command.ErrNotFound
	}
	if errors.Is(err, adminauth.ErrUnauthenticated) {
		return command.ErrUnauthenticated
	}
	return err
}

func boxText(v string, max int) bool {
	return strings.TrimSpace(v) != "" && utf8.RuneCountInString(v) <= max && !strings.ContainsRune(v, 0)
}

func boxConfigure(in BoxInput, e *boxEvent) error {
	if _, err := hashtagName(in.Tag); err != nil {
		return command.ErrInvalid
	}
	if in.StartsAt.IsZero() || in.OpensAt.IsZero() || !in.StartsAt.Before(in.OpensAt) || !boxText(in.Name, 80) || !boxText(in.Category, 40) || strings.ContainsRune(in.Description, 0) || utf8.RuneCountInString(in.Description) > 2000 || len(in.Kinds) == 0 || len(in.Kinds) > 50 {
		return command.ErrInvalid
	}
	for i, k := range in.Kinds {
		k = strings.TrimSpace(k)
		if !boxText(k, 40) || slices.Contains(in.Kinds[:i], k) {
			return command.ErrInvalid
		}
		in.Kinds[i] = k
	}
	var prior []string
	if e.Started {
		if json.Unmarshal(e.Kinds, &prior) != nil || !slices.Equal(prior, in.Kinds) || !e.StartsAt.Equal(in.StartsAt) || !e.OpensAt.Equal(in.OpensAt) || e.Category != in.Category || e.Tag != in.Tag {
			return command.ErrConflict
		}
	}
	e.Name, e.Description, e.StartsAt, e.OpensAt = in.Name, in.Description, in.StartsAt, in.OpensAt
	e.Category, e.Tag = in.Category, in.Tag
	e.Kinds, _ = json.Marshal(in.Kinds)
	return nil
}

// 只串行化排期变更。业务写入先锁心愿，再共享锁期次，避免倒序等待。
func saveBoxEvent(tx *command.Tx, r BoxRequest, in BoxInput) (string, error) {
	db := tx.DB()
	if err := db.Exec("SELECT pg_advisory_xact_lock(724953128)").Error; err != nil {
		return "", err
	}
	var e boxEvent
	if r.Op != "create" {
		if err := db.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&e, "id=?", r.ID).Error; err != nil {
			return "", boxError(err)
		}
		if in.ExpectedVersion != e.Version {
			return "", command.ErrVersionConflict
		}
	}
	var now time.Time
	if err := db.Raw("SELECT clock_timestamp()").Scan(&now).Error; err != nil {
		return "", err
	}
	if r.Op == "create" {
		e.ID = uuid.NewString()
		e.CreatedAt = now
		e.Epoch = 1
	}
	e.Started = e.Started || e.Enabled && !now.Before(e.StartsAt)
	if r.Op == "toggle" {
		if in.Enabled == nil {
			return "", command.ErrInvalid
		}
		if *in.Enabled && !e.Enabled {
			// 排期锁涵盖所有期次，第二个请求读到第一个请求提交后的启用状态。
			var occupied bool
			if err := db.Raw("SELECT EXISTS (SELECT 1 FROM public.task_box_events WHERE enabled)").Scan(&occupied).Error; err != nil {
				return "", err
			}
			if occupied {
				return "", command.ErrTaskBoxAlreadyEnabled
			}
		}
		if e.Enabled != *in.Enabled {
			e.Epoch++
		}
		e.Enabled = *in.Enabled
	} else if err := boxConfigure(in, &e); err != nil {
		return "", err
	}
	if e.Enabled {
		if !e.Started && !now.Before(e.OpensAt) {
			return "", command.ErrConflict
		}
		if now.Before(e.OpensAt) {
			var count int64
			if err := db.Model(&boxEvent{}).Where("id<>? AND (enabled OR started) AND starts_at<? AND opens_at>? AND opens_at>?", e.ID, e.OpensAt, e.StartsAt, now).Count(&count).Error; err != nil {
				return "", err
			}
			if count > 0 {
				return "", command.ErrConflict
			}
		}
		e.Started = e.Started || !now.Before(e.StartsAt)
	}
	e.Version++
	e.UpdatedAt = now
	if err := db.Save(&e).Error; err != nil {
		return "", err
	}
	snapshot, _ := json.Marshal(e)
	return e.ID, db.Create(&entity.TaskBoxLog{ID: uuid.NewString(), EventID: e.ID, AdminID: tx.Actor().ID, Action: r.Op, Version: e.Version, CreatedAt: now, Snapshot: snapshot}).Error
}

func boxAdmin(ctx context.Context, db *gorm.DB, r BoxRequest) error {
	// 后台会话函数依赖数据库账号锁，不能走只读副本。
	perm := ""
	switch r.Op {
	case "events", "create", "update", "toggle":
		perm = "task_box_configuration"
	case "history":
		perm = "task_box_history"
	}
	actor, err := adminauth.AuthorizeCommunity(ctx, db, r.Token, perm)
	if r.Op == "events" && errors.Is(err, command.ErrForbidden) {
		_, err = adminauth.AuthorizeCommunity(ctx, db, r.Token, "task_box_history")
	}
	if err != nil {
		return boxError(err)
	}
	if perm == "" && !slices.Contains(actor.Roles, "review_operator") && !slices.Contains(actor.Roles, "super_admin") {
		return command.ErrForbidden
	}
	return nil
}

func boxPage[T any](r BoxRequest, items []T) boxMap {
	n := len(items)
	start := min((r.Page-1)*r.Size, n)
	if items == nil {
		items = []T{}
	}
	return boxMap{"items": items[start:min(start+r.Size, n)], "total": n, "page": r.Page, "page_size": r.Size}
}

func boxEvents(db *gorm.DB, r BoxRequest, now time.Time) (any, error) {
	q := db.Order("starts_at DESC,id")
	if r.Op == "public" {
		q = q.Where("enabled AND starts_at<=?", now)
	}
	var list []boxEvent
	if err := q.Find(&list).Error; err != nil {
		return nil, err
	}
	var result []boxEventView
	for _, e := range list {
		item := viewEvent(e, now)
		if r.Phase != "" && r.Phase != item.Phase || !strings.Contains(e.Name+" "+e.Category+" "+e.Tag, r.Query) {
			continue
		}
		result = append(result, item)
	}
	page := boxPage(r, result)
	page["server_time"] = now
	return page, nil
}

func boxPublicHistory(db *gorm.DB, r BoxRequest, now time.Time) (any, error) {
	// 停收的期次仍以原开盒时间进入往期。过期且从未启动的草稿不会公开。
	query := db.Model(&boxEvent{}).Where("(enabled OR started) AND opens_at <= ?", now)
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, err
	}
	var list []boxEvent
	if err := query.Order("opens_at DESC, id DESC").Limit(r.Size).Offset((r.Page - 1) * r.Size).Find(&list).Error; err != nil {
		return nil, err
	}
	result := make([]boxEventView, 0, len(list))
	for _, event := range list {
		result = append(result, viewEvent(event, now))
	}
	return boxMap{"items": result, "total": total, "page": r.Page, "page_size": r.Size, "server_time": now}, nil
}

func boxPublicEvent(db *gorm.DB, id string, now time.Time) (boxEventView, error) {
	var event boxEvent
	err := db.Where("id = ? AND ((enabled AND starts_at <= ?) OR (started AND opens_at <= ?))", id, now, now).Take(&event).Error
	if err != nil {
		return boxEventView{}, err
	}
	return viewEvent(event, now), nil
}
