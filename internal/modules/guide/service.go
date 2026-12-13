// Package guide 管理用户攻略、独立版本审核及公开互动。
package guide

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlog "gorm.io/gorm/logger"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// StudentLookup 提供已确认属于当前有效会话的学生账号标识。
type StudentLookup func(context.Context, string, string) (string, error)

// WordlistCheck 对正式稿件字段核对当前词库，返回是否有需人工复核的命中。
type WordlistCheck func(context.Context, *gorm.DB, []string) (bool, error)

// Service 使用共用命令回执和独立版本模型管理攻略。
type Service struct {
	db               *gorm.DB
	engine           *command.Engine
	student          StudentLookup
	text             command.PublicTextCheck
	image            command.PublicImageCheck
	wordlists        WordlistCheck
	secret           []byte
	pauseSubmissions bool
}

// New 组装正式服务和本地开发所共用的持久化攻略模块。
func New(db *gorm.DB, log *zap.Logger, cfg command.Config, seed []byte,
	student StudentLookup, text command.PublicTextCheck, image command.PublicImageCheck,
	wordlists WordlistCheck, pauseSubmissions bool) (*Service, error) {
	engine, err := command.New(db, log, cfg)
	if err != nil {
		return nil, err
	}
	secret, err := securedata.LookupDigest(seed, "community_guide_private_inputs", "v1")
	if err != nil || student == nil {
		return nil, command.ErrInvalid
	}
	return &Service{
		db:     db.Session(&gorm.Session{Logger: gormlog.Default.LogMode(gormlog.Silent)}),
		engine: engine, student: student, text: text, image: image, wordlists: wordlists,
		secret: secret, pauseSubmissions: pauseSubmissions,
	}, nil
}

func validID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func validText(value string) bool {
	return value != "" && utf8.ValidString(value) && !strings.ContainsRune(value, '\x00')
}

func validCategory(value string) bool {
	return slices.Contains([]string{"life", "competition", "innovation", "food", "travel", "other"}, value)
}

func missing(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return command.ErrNotFound
	}
	return err
}

func liveGuides(db *gorm.DB) *gorm.DB {
	return db.Model(&entity.CommunityGuide{}).Where(
		"community_guides.status<>'deleted' AND EXISTS (SELECT 1 FROM public.accounts a WHERE a.id=community_guides.owner_id AND a.lifecycle='active')")
}

func guideRow(db *gorm.DB, id, owner string, public, lock bool) (row entity.CommunityGuide, err error) {
	if !validID(id) {
		return row, command.ErrNotFound
	}
	q := liveGuides(db).Where("community_guides.id=?", id)
	if owner != "" {
		q = q.Where("owner_id=?", owner)
	}
	if public {
		q = q.Where("public_attempt IS NOT NULL AND NOT hidden")
	}
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err = missing(q.Take(&row).Error)
	return
}

func attemptRow(db *gorm.DB, id string, lock bool) (row entity.CommunityGuideAttempt, err error) {
	if !validID(id) {
		return row, command.ErrNotFound
	}
	q := db.Where("id=?", id)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err = missing(q.Take(&row).Error)
	return
}

func saveGuide(db *gorm.DB, row entity.CommunityGuide) error {
	return db.Model(&entity.CommunityGuide{}).Where("id=?", row.ID).Select("*").Omit("id").Updates(&row).Error
}

func allowedRoles(access string) []string {
	switch access {
	case "review":
		return []string{"super_admin", "review_operator"}
	case "governance":
		return []string{"super_admin", "crisis_operator"}
	default:
		return []string{"super_admin", "review_operator", "crisis_operator"}
	}
}

func canOperate(actor command.Actor, access string) bool {
	for _, role := range allowedRoles(access) {
		if slices.Contains(actor.Roles, role) {
			return true
		}
	}
	return false
}

func (s *Service) adminRead(ctx context.Context, token, access, permission string, read func(*gorm.DB, command.Actor) error, opts ...*sql.TxOptions) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		actor, err := adminauth.AuthorizeCommunity(ctx, tx, token, permission)
		if err != nil {
			return err
		}
		if permission == "" && !canOperate(actor, access) {
			return command.ErrForbidden
		}
		return read(tx, actor)
	}, opts...)
}

func (s *Service) digest(data []byte) []byte {
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}

type mutation struct {
	token, key, rid         string
	method, path, kind      string
	adminAccess, permission string
	request                 any
	authorize               func(*command.Tx) error
	apply                   func(*command.Tx) (string, error)
	resolve                 func(*command.Tx, string) error
}

func (s *Service) execute(ctx context.Context, m mutation) error {
	payload, err := json.Marshal(m.request)
	if err != nil {
		return command.ErrInvalid
	}
	d := command.Definition{
		RetainReceipt: true, Kind: "guide." + m.kind, ResourcePath: "/api/v1" + m.path,
		Method: m.method, ActorKind: "student", Access: command.Ordinary,
		Discover: func(context.Context, *gorm.DB, command.Subject) (command.Discovery, error) {
			return command.Discovery{}, nil
		},
		Authorize: func(ctx context.Context, tx *command.Tx) error {
			if m.adminAccess != "" && m.permission == "" {
				if _, err := adminauth.AuthorizeCommunity(ctx, tx.DB(), m.token, ""); err != nil {
					return err
				}
			}
			if m.authorize != nil {
				return m.authorize(tx)
			}
			return nil
		},
		Apply: func(_ context.Context, tx *command.Tx) (string, error) {
			return m.apply(tx)
		},
		Resolve: func(_ context.Context, tx *command.Tx, id string) error {
			if m.resolve != nil {
				return m.resolve(tx, id)
			}
			return nil
		},
	}
	if m.adminAccess != "" {
		d.ActorKind, d.Access = "admin", ""
		if m.permission == "" {
			d.AllowedRoles = allowedRoles(m.adminAccess)
		} else {
			d.AdminPermission = func(ctx context.Context, tx *command.Tx) error {
				_, err := adminauth.AuthorizeCommunity(ctx, tx.DB(), m.token, m.permission)
				return err
			}
		}
	}
	_, err = s.engine.Execute(ctx, d, command.Input{
		Token: m.token, IdempotencyKey: m.key, RequestID: m.rid, Request: s.digest(payload),
	})
	return err
}

func guideAudit(tx *command.Tx, operation, target, reason string, before, after any) error {
	trace := entity.CommunityGuideAction{
		ID: uuid.NewString(), OperatorID: tx.Actor().ID, TargetID: target, Operation: operation,
		Reason: reason, ChangedAt: tx.Now(),
	}
	var err error
	if trace.Before, err = json.Marshal(before); err != nil {
		return err
	}
	if trace.After, err = json.Marshal(after); err != nil {
		return err
	}
	return tx.DB().Create(&trace).Error
}

// Page 提供以筛选范围绑定的下一页游标。
type Page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

type cursor struct {
	Scope string
	At    time.Time
	ID    string
}

func (s *Service) cursorScope(scope string) string {
	return base64.RawURLEncoding.EncodeToString(s.digest([]byte("guide.cursor.scope\x00" + scope)))
}

func (s *Service) encodeCursor(point cursor) string {
	point.Scope = s.cursorScope(point.Scope)
	data, _ := json.Marshal(point)
	return base64.RawURLEncoding.EncodeToString(append(s.digest(data), data...))
}

func (s *Service) decodeCursor(value, scope string) (out cursor, err error) {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(raw) <= sha256.Size || len(raw) > 1024 {
		return out, command.ErrInvalid
	}
	signature, data := raw[:sha256.Size], raw[sha256.Size:]
	if !hmac.Equal(signature, s.digest(data)) || json.Unmarshal(data, &out) != nil ||
		out.Scope != s.cursorScope(scope) || !validID(out.ID) {
		return cursor{}, command.ErrInvalid
	}
	return
}

func (s *Service) readActor(ctx context.Context, token, rid string) (string, error) {
	if token == "" {
		return "", nil
	}
	return s.student(ctx, token, rid)
}

func applyCursor(q *gorm.DB, point cursor, at, id string) *gorm.DB {
	return q.Where("("+at+","+id+") < (?,?)", point.At, point.ID)
}
