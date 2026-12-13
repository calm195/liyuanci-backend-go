// Package publishingpolicy 管理公开内容的学生认证门槛及其变更审计。
package publishingpolicy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// Snapshot 是公开配置和后台管理接口共享的当前策略。
type Snapshot struct {
	GuideRequiresVerification   bool  `json:"-"`
	Version                     int64 `json:"version"`
	WhisperRequiresVerification bool  `json:"whisper_requires_verification"`
	WishRequiresVerification    bool  `json:"wish_requires_verification"`
	CommentRequiresVerification bool  `json:"comment_requires_verification"`
}

// SaveInput 必须完整指定三项布尔值，空值不能解释为关闭。
type SaveInput struct {
	GuideRequiresVerification   *bool `json:"guide_requires_verification,omitempty"`
	ExpectedVersion             int64 `json:"expected_version"`
	WhisperRequiresVerification *bool `json:"whisper_requires_verification"`
	WishRequiresVerification    *bool `json:"wish_requires_verification"`
	CommentRequiresVerification *bool `json:"comment_requires_verification"`
}

// Kind 表示接受认证策略控制的写入类型。
type Kind int

const (
	Whisper Kind = iota + 1
	Wish
	Comment
	Guide
)

// Service 通过同一数据库保存策略、审计及幂等回执。
type Service struct {
	db     *gorm.DB
	log    *zap.Logger
	engine *command.Engine
	cfg    command.Config
}

// New 构造发布认证策略服务。
func New(db *gorm.DB, log *zap.Logger, cfg command.Config) (*Service, error) {
	engine, err := command.New(db, log, cfg)
	if err != nil {
		return nil, err
	}
	return &Service{db: db, log: log, engine: engine, cfg: cfg}, nil
}

func project(row entity.ContentPublishingPolicy) Snapshot {
	return Snapshot{
		Version:                     row.Version,
		GuideRequiresVerification:   row.GuideRequiresVerification,
		WhisperRequiresVerification: row.WhisperRequiresVerification,
		WishRequiresVerification:    row.WishRequiresVerification,
		CommentRequiresVerification: row.CommentRequiresVerification,
	}
}

func readRow(ctx context.Context, db *gorm.DB, update bool) (entity.ContentPublishingPolicy, error) {
	q := db.WithContext(ctx)
	if update {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var row entity.ContentPublishingPolicy
	if err := q.Where("id=1").Take(&row).Error; err != nil {
		return row, command.ErrUnavailable
	}
	return row, nil
}

// Read 从当前数据库事务读取公开策略。
func Read(ctx context.Context, db *gorm.DB) (Snapshot, error) {
	row, err := readRow(ctx, db, false)
	if err != nil {
		return Snapshot{}, err
	}
	return project(row), nil
}

// Admit 仅放宽学生认证校验。会话、处罚、对象和内容规则仍由调用方执行。
// 返回的版本可在与当前内容或审核任务相同的事务里记录免认证资格。
func Admit(ctx context.Context, db *gorm.DB, kind Kind, verification string) (*int64, error) {
	if verification == "verified" {
		return nil, nil
	}
	policy, err := Read(ctx, db)
	if err != nil {
		return nil, err
	}
	var required bool
	switch kind {
	case Whisper:
		required = policy.WhisperRequiresVerification
	case Wish:
		required = policy.WishRequiresVerification
	case Comment:
		required = policy.CommentRequiresVerification
	case Guide:
		required = policy.GuideRequiresVerification
	default:
		return nil, command.ErrInternal
	}
	if required {
		return nil, command.ErrVerificationRequired
	}
	return &policy.Version, nil
}

// AdmitStudent 使用命令事务已锁定的学生账号复核首次写入。
func AdmitStudent(ctx context.Context, tx *command.Tx, kind Kind) (*int64, error) {
	guard, ok := tx.Guard(tx.Actor().ID)
	if !ok {
		return nil, command.ErrInternal
	}
	return Admit(ctx, tx.DB(), kind, guard.Verification)
}

// Allowed 使用同一资格规则投影可用动作，认证未通过时仍可读取数据。
func Allowed(ctx context.Context, db *gorm.DB, kind Kind, verification string) (bool, error) {
	_, err := Admit(ctx, db, kind, verification)
	if errors.Is(err, command.ErrVerificationRequired) {
		return false, nil
	}
	return err == nil, err
}

// Public 读取当前公开配置，并限制数据库等待时间。
func (s *Service) Public(ctx context.Context, rid string) (_ Snapshot, err error) {
	defer s.complete("读取公开发布认证策略", rid, time.Now(), &err)
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	return Read(ctx, s.db)
}

// Admin 在同一只读快照内复核后台会话、当前超管角色及策略。
func (s *Service) Admin(ctx context.Context, token, rid string) (out Snapshot, err error) {
	defer s.complete("读取后台发布认证策略", rid, time.Now(), &err)
	if token == "" {
		return out, command.ErrUnauthenticated
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		digest := sha256.Sum256([]byte(token))
		var admin entity.AdminAccount
		failure := db.Table("public.admin_accounts AS a").Select("a.id").
			Joins("JOIN public.sessions s ON s.admin_id=a.id AND s.subject_kind='admin'").
			Where("s.token_hash=? AND a.status='active' AND s.auth_epoch=a.auth_epoch AND s.revoked_at IS NULL AND s.expires_at>clock_timestamp()", digest[:]).
			Take(&admin).Error
		if errors.Is(failure, gorm.ErrRecordNotFound) {
			return command.ErrUnauthenticated
		}
		if failure != nil {
			return command.ErrUnavailable
		}
		var count int64
		if failure = db.Model(&entity.AdminRoleBinding{}).Where("admin_id=? AND role='super_admin'", admin.ID).Count(&count).Error; failure != nil {
			return command.ErrUnavailable
		}
		if count != 1 {
			return command.ErrForbidden
		}
		out, failure = Read(ctx, db)
		return failure
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return
}

// Save 串行写入当前版本并记录前后策略，同幂等键原样返回对应成功结果。
func (s *Service) Save(ctx context.Context, token, key, rid string, input SaveInput) (out Snapshot, err error) {
	defer s.complete("保存发布认证策略", rid, time.Now(), &err)
	if input.ExpectedVersion < 1 || input.WhisperRequiresVerification == nil ||
		input.WishRequiresVerification == nil || input.CommentRequiresVerification == nil {
		return out, command.ErrInvalid
	}
	d := command.Definition{
		Kind:         "content_publishing_policy.save",
		Method:       "PUT",
		ResourcePath: "/api/v1/admin/content-publishing-policy",
		ActorKind:    "admin",
		AllowedRoles: []string{"super_admin"},
		Discover: func(context.Context, *gorm.DB, command.Subject) (command.Discovery, error) {
			return command.Discovery{}, nil
		},
		Authorize: func(context.Context, *command.Tx) error { return nil },
		Apply: func(ctx context.Context, tx *command.Tx) (string, error) {
			before, failure := readRow(ctx, tx.DB(), true)
			if failure != nil {
				return "", failure
			}
			if before.Version != input.ExpectedVersion {
				return "", command.ErrVersionConflict
			}
			after := entity.ContentPublishingPolicy{
				GuideRequiresVerification:   before.GuideRequiresVerification,
				ID:                          before.ID,
				Version:                     before.Version + 1,
				WhisperRequiresVerification: *input.WhisperRequiresVerification,
				WishRequiresVerification:    *input.WishRequiresVerification,
				CommentRequiresVerification: *input.CommentRequiresVerification,
			}
			if input.GuideRequiresVerification != nil {
				after.GuideRequiresVerification = *input.GuideRequiresVerification
			}
			if failure = tx.DB().Save(&after).Error; failure != nil {
				return "", failure
			}
			initial, failure := json.Marshal(VersionTwo(project(before)))
			if failure != nil {
				return "", failure
			}
			updated, failure := json.Marshal(VersionTwo(project(after)))
			if failure != nil {
				return "", failure
			}
			audit := entity.ContentPublishingPolicyAction{
				ID: uuid.NewString(), Version: after.Version, ActorID: tx.Actor().ID, Before: initial, After: updated, At: tx.Now(),
			}
			return audit.ID, tx.DB().Create(&audit).Error
		},
		Resolve: func(ctx context.Context, tx *command.Tx, id string) error {
			var audit entity.ContentPublishingPolicyAction
			if failure := tx.DB().WithContext(ctx).Where("id=?", id).Take(&audit).Error; failure != nil {
				return failure
			}
			var saved VersionTwoSnapshot
			if err := json.Unmarshal(audit.After, &saved); err != nil {
				return err
			}
			out = saved.Snapshot
			out.GuideRequiresVerification = saved.GuideRequiresVerification
			return nil
		},
	}
	_, err = s.engine.Execute(ctx, d, command.Input{Token: token, IdempotencyKey: key, RequestID: rid, Request: input})
	if err != nil {
		out = Snapshot{}
	}
	return
}

func (s *Service) complete(message, rid string, start time.Time, err *error) {
	result := "success"
	if *err != nil {
		result = "failure"
	}
	s.log.Info(message, zap.String("request_id", rid), zap.String("result", result), zap.Duration("duration", time.Since(start)))
}

// VersionTwoSnapshot 明确包含攻略开关，兼容老客户端原有响应结构。
type VersionTwoSnapshot struct {
	Snapshot
	GuideRequiresVerification bool `json:"guide_requires_verification"`
}

// VersionTwo 生成显式协商的策略响应及完整审计投影。
func VersionTwo(policy Snapshot) VersionTwoSnapshot {
	return VersionTwoSnapshot{Snapshot: policy, GuideRequiresVerification: policy.GuideRequiresVerification}
}
