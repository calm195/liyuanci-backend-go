package adminauth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/care"
)

// LegacyCard 首次归并时供超管对照的原始卡片配置，不含收件人。
type LegacyCard struct {
	Version     string `json:"version"`
	Source      string `json:"source"`
	VerifiedAt  string `json:"verified_at"`
	Hotline     string `json:"hotline_24_hours"`
	Appointment string `json:"appointment"`
	Notice      string `json:"notice"`
}

// CareView 版本为零表示原有资料尚未统一发布。
type CareView struct {
	care.Version
	Legacy        *LegacyCard `json:"legacy,omitempty"`
	LegacyVersion int64       `json:"legacy_version,omitempty"`
	Revision      string      `json:"revision"`
}

// CareInput 发布必须确认全天服务，携带与预览内容对应的版本和来源摘要。
type CareInput struct {
	ExpectedVersion *int64 `json:"expected_version"`
	Revision        string `json:"revision"`
	Confirmed       bool   `json:"confirmed_24_hours"`
	care.Resources
}

// LegacyCare 在首次归并前提供两种旧配置。
type LegacyCare func(context.Context) (CareView, error)

func (s *Service) careAuthorization(ctx context.Context, db *gorm.DB, token string) (string, time.Time, error) {
	if e := s.lockTimeout(ctx, db); e != nil {
		return "", time.Time{}, e
	}
	actor, now, e := s.authorized(ctx, db, token)
	if e != nil {
		return "", now, e
	}
	account, e := projection(ctx, db, actor.ID)
	if e != nil {
		return "", now, e
	}
	if !slices.Contains(account.Roles, "super_admin") {
		return "", now, ErrForbidden
	}
	return actor.ID, now, nil
}

func readCare(ctx context.Context, db *gorm.DB, legacy LegacyCare) (out CareView, err error) {
	out.Version, err = care.Latest(ctx, db)
	if err != nil {
		return out, err
	}
	if out.Version.Version == 0 {
		out, err = legacy(ctx)
		if err != nil {
			return out, err
		}
	}
	return withRevision(out), nil
}

func withRevision(out CareView) CareView {
	body, _ := json.Marshal(out)
	digest := sha256.Sum256(body)
	out.Revision = hex.EncodeToString(digest[:])
	return out
}

// CareConfiguration 获取配置或在同一授权事务中发布。重放仅返回该次发布的版本。
func (s *Service) CareConfiguration(ctx context.Context, token, key, requestID string, legacy LegacyCare, input *CareInput) (out CareView, err error) {
	start := time.Now()
	defer func() {
		if recover() != nil {
			err = command.ErrInternal
		}
		err = normalize(err)
		if err != nil {
			out = CareView{}
		}
		s.complete("care_resources", requestID, start, err)
	}()
	ctx, cancel := context.WithTimeout(ctx, s.config.Command.Timeout)
	defer cancel()
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		actor, now, e := s.careAuthorization(ctx, db, token)
		if e != nil {
			return e
		}
		if input == nil {
			out, e = readCare(ctx, db, legacy)
			return e
		}
		if key == "" || input.ExpectedVersion == nil || !input.Confirmed || !input.Valid() || input.VerifiedOn > now.UTC().Add(8*time.Hour).Format(time.DateOnly) {
			return ErrInvalid
		}
		out, e = s.publishCare(ctx, db, actor, key, legacy, input)
		return e
	})
	return out, err
}

func (s *Service) publishCare(ctx context.Context, db *gorm.DB, actor, key string, legacy LegacyCare, input *CareInput) (CareView, error) {
	// 锁住发布顺序，包括两名管理员并发首次归并的情况。重试先查原回执再校验版本。
	if e := db.Exec("SELECT pg_advisory_xact_lock(hashtext('care_resource_versions'))").Error; e != nil {
		return CareView{}, e
	}
	body, _ := json.Marshal(input)
	digest := sha256.Sum256(body)
	keyHash := keyedDigest(s.config.ReceiptKey, "care_resources\x00"+key)
	var receipt entity.CareResourceVersion
	result := db.Where("actor_id=? AND key_hash=?", actor, keyHash).Limit(1).Find(&receipt)
	if result.Error != nil {
		return CareView{}, result.Error
	}
	if result.RowsAffected != 0 {
		if !bytes.Equal(digest[:], receipt.BodyHash) {
			return CareView{}, command.ErrIdempotencyConflict
		}
		return withRevision(CareView{Version: care.Version{Version: receipt.Version, Resources: input.Resources}}), nil
	}
	current, e := readCare(ctx, db, legacy)
	if e != nil {
		return CareView{}, e
	}
	if *input.ExpectedVersion != current.Version.Version || input.Revision != current.Revision {
		return CareView{}, command.ErrVersionConflict
	}
	// 不允许因只修改两项必填渠道而删除其他公共条目。
	if len(input.Channels) < len(current.Channels) {
		return CareView{}, ErrInvalid
	}
	version := max(current.Version.Version, current.LegacyVersion) + 1
	if version < 1 || version > 9007199254740991 {
		return CareView{}, ErrConflict
	}
	snapshot, _ := json.Marshal(input.Resources)
	row := entity.CareResourceVersion{Version: version, Resource: snapshot, ActorID: actor, KeyHash: keyHash, BodyHash: digest[:]}
	if e = db.Create(&row).Error; e != nil {
		return CareView{}, e
	}
	return withRevision(CareView{Version: care.Version{Version: version, Resources: input.Resources}}), nil
}
