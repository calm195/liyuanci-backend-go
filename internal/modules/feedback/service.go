// Package feedback 实现本人建议、运营办结和站内回复。
package feedback

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"
	gormlog "gorm.io/gorm/logger"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// Service 通过共用命令引擎落实权限、版本及幂等。
type Service struct {
	db         *gorm.DB
	engine     *command.Engine
	codec      *securedata.Codec
	logger     *zap.Logger
	cfg        command.Config
	receiptKey []byte
}

// New 构造服务，不拥有依赖连接。
func New(db *gorm.DB, logger *zap.Logger, codec *securedata.Codec, cfg command.Config, purposeSeed []byte) (*Service, error) {
	if codec == nil {
		return nil, command.ErrInvalid
	}
	receiptKey, err := securedata.LookupDigest(purposeSeed, "feedback_command_receipt", "v1")
	if err != nil {
		return nil, command.ErrInvalid
	}
	engine, err := command.New(db, logger, cfg)
	if err != nil {
		return nil, err
	}
	return &Service{
		db:     db.Session(&gorm.Session{Logger: gormlog.Default.LogMode(gormlog.Silent)}),
		engine: engine, codec: codec, logger: logger, cfg: cfg, receiptKey: receiptKey,
	}, nil
}

// Receipt 在提交重放时保持首次回执。
type Receipt struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	Version   int64     `json:"version"`
}

// OwnDetail 为本人展示当前回复。
type OwnDetail struct {
	Receipt
	Body       string     `json:"body"`
	Reply      *string    `json:"reply"`
	ResolvedAt *time.Time `json:"resolved_at"`
}

// AdminItem 仅向运营工作台投影简述和办结元数据。
type AdminItem struct {
	Receipt
	Summary    string     `json:"summary"`
	ResolvedBy *string    `json:"resolved_by"`
	ResolvedAt *time.Time `json:"resolved_at"`
}

// AdminDetail 包含已授权读取的反馈原文与当前回复。
type AdminDetail struct {
	AdminItem
	Body  string  `json:"body"`
	Reply *string `json:"reply"`
}

// AdminPage 采用显式页码及分组计数。
type AdminPage struct {
	Items []AdminItem `json:"items"`
	Page  int         `json:"page"`
	Limit int         `json:"limit"`
	Total int64       `json:"total"`
}

// Resolution 按当前版本提交回复并办结。
type Resolution struct {
	Reply           string `json:"reply"`
	ExpectedVersion int64  `json:"expected_version"`
}

func validID(id string) bool {
	parsed, e := uuid.Parse(id)
	return e == nil && parsed.String() == id && parsed != uuid.Nil
}

func validText(value string, limit int) bool {
	return value != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= limit && !strings.ContainsRune(value, '\x00')
}

func (s *Service) receiptDigest(operation, key, body string) []byte {
	encoded, _ := json.Marshal([3]string{operation, key, body})
	defer clear(encoded)
	mac := hmac.New(sha256.New, s.receiptKey)
	_, _ = mac.Write(encoded)
	return mac.Sum(nil)
}

func (s *Service) seal(ctx context.Context, id, purpose, value string) (json.RawMessage, error) {
	raw := []byte(value)
	defer clear(raw)
	encoded, err := s.codec.Encrypt(ctx, securedata.Binding{Purpose: purpose, ObjectID: id, Version: 1}, raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(encoded)
}

func (s *Service) open(ctx context.Context, id, purpose string, value json.RawMessage) (string, error) {
	var encoded securedata.Envelope
	if json.Unmarshal(value, &encoded) != nil {
		return "", command.ErrUnavailable
	}
	bytes, err := s.codec.Decrypt(ctx, securedata.Binding{Purpose: purpose, ObjectID: id, Version: 1}, encoded)
	if err != nil {
		return "", err
	}
	defer clear(bytes)
	return string(bytes), nil
}

func receipt(row entity.Feedback) Receipt {
	return Receipt{ID: row.ID, Status: row.Status, CreatedAt: row.CreatedAt.UTC(), Version: row.Version}
}

// Submit 保存本人待处理建议，普通登录权限即可使用。
func (s *Service) Submit(ctx context.Context, token, key, rid, body string) (out Receipt, err error) {
	body = strings.TrimSpace(body)
	if !validText(body, 500) {
		return Receipt{}, command.ErrInvalid
	}
	d := command.Definition{
		RetainReceipt: true,
		Kind:          "feedback.submit",
		Method:        "POST",
		ResourcePath:  "/api/v1/me/feedback",
		ActorKind:     "student",
		Access:        command.Ordinary,
		Discover: func(context.Context, *gorm.DB, command.Subject) (command.Discovery, error) {
			return command.Discovery{}, nil
		},
		Authorize: func(context.Context, *command.Tx) error { return nil },
	}
	d.Apply = func(ctx context.Context, tx *command.Tx) (string, error) {
		id := uuid.NewString()
		cipher, e := s.seal(ctx, id, "feedback_body", body)
		if e != nil {
			return "", e
		}
		row := entity.Feedback{
			ID: id, AccountID: tx.Actor().ID, Version: 1, Status: "pending", BodyCipher: cipher, CreatedAt: tx.Now(),
		}
		return id, tx.DB().WithContext(ctx).Create(&row).Error
	}
	d.Resolve = func(ctx context.Context, tx *command.Tx, id string) error {
		row, e := find(tx.DB().WithContext(ctx), id, tx.Actor().ID)
		if e == nil {
			out = Receipt{ID: row.ID, Status: "pending", Version: 1, CreatedAt: row.CreatedAt.UTC()}
		}
		return e
	}
	_, err = s.engine.Execute(ctx, d, command.Input{
		Token: token, IdempotencyKey: key, RequestID: rid, Request: s.receiptDigest(d.Kind, key, body),
	})
	if err != nil {
		return Receipt{}, err
	}
	return out, nil
}

// Resolve 原子保存运营回复、审计与唯一一条站内通知。
func (s *Service) Resolve(ctx context.Context, token, key, rid, id string, in Resolution) (out AdminDetail, err error) {
	in.Reply = strings.TrimSpace(in.Reply)
	if !validID(id) || !validText(in.Reply, 2000) || in.ExpectedVersion < 1 {
		return AdminDetail{}, command.ErrInvalid
	}
	resource := command.Resource{Kind: command.Feedback, ID: id}
	d := command.Definition{
		RetainReceipt:        true,
		Kind:                 "feedback.resolve",
		Method:               "POST",
		ResourcePath:         "/api/v1/admin/feedback/" + id + "/resolve",
		ActorKind:            "admin",
		AllowedRoles:         []string{"review_operator", "super_admin"},
		RequiredExpectations: []string{"expected_version"},
	}
	d.Discover = func(ctx context.Context, db *gorm.DB, _ command.Subject) (command.Discovery, error) {
		return discover(db.WithContext(ctx), id)
	}
	d.Authorize = func(ctx context.Context, tx *command.Tx) error {
		row, e := find(tx.DB().WithContext(ctx), id, "")
		if e != nil {
			return e
		}
		guard, ok := tx.Guard(row.AccountID)
		if !ok || guard.Lifecycle != "active" {
			return command.ErrNotFound
		}
		return nil
	}
	d.Apply = func(ctx context.Context, tx *command.Tx) (string, error) {
		db := tx.DB().WithContext(ctx)
		row, e := find(db, id, "")
		if e != nil {
			return "", e
		}
		if row.Status != "pending" {
			return "", command.ErrVersionConflict
		}
		reply, e := s.seal(ctx, id, "feedback_reply", in.Reply)
		if e != nil {
			return "", e
		}
		write := db.Model(&entity.Feedback{}).Where("id=? AND version=? AND status='pending'", id, in.ExpectedVersion).
			Updates(map[string]any{
				"status": "resolved", "reply_cipher": reply, "resolved_by": tx.Actor().ID,
				"resolved_at": tx.Now(), "version": gorm.Expr("version+1"),
			})
		if write.Error != nil {
			return "", write.Error
		}
		if write.RowsAffected != 1 {
			return "", command.ErrVersionConflict
		}
		e = db.Create(&entity.Notification{
			ID: uuid.NewString(), RecipientID: row.AccountID, Type: "feedback_reply", TargetRef: id, CreatedAt: tx.Now(),
		}).Error
		if e != nil {
			return "", e
		}
		return id, audit(db, tx.Actor().ID, id, "feedback.resolve")
	}
	d.Resolve = func(ctx context.Context, tx *command.Tx, ref string) error {
		if ref != id {
			return command.ErrNotFound
		}
		db := tx.DB().WithContext(ctx)
		row, e := find(db, id, "")
		if e != nil {
			return e
		}
		out, e = s.adminProjection(ctx, db, row)
		return e
	}
	_, err = s.engine.Execute(ctx, d, command.Input{
		Token: token, IdempotencyKey: key, RequestID: rid, Request: s.receiptDigest(d.Kind, key, in.Reply),
		Expectations: []command.Expectation{{Name: "expected_version", Target: resource, Value: in.ExpectedVersion}},
	})
	if err != nil {
		return AdminDetail{}, err
	}
	return out, nil
}
