package wish

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// SetCommentIdentities 在注册路由时注入两域共用的署名服务。
func (s *Service) SetCommentIdentities(provider CommentIdentityService) {
	s.commentIdentities = provider
}

// CommentIdentities 在本人会话下仅返回候选，不开放悄悄话写入。
func (s *Service) CommentIdentities(ctx context.Context, token, rid string, capabilities bool) (out any, err error) {
	defer s.queryDone("comment.identities", rid, time.Now(), &err)
	err = s.readTransaction(ctx, func(db *gorm.DB, now time.Time) error {
		actor, e := currentReader(ctx, db, token, now)
		if e != nil {
			return e
		}
		if capabilities {
			return nil
		}
		if s.commentIdentities == nil {
			return command.ErrUnavailable
		}
		out, e = s.commentIdentities.CommentChoices(ctx, db, actor, now)
		return e
	})
	return
}

// DecryptCommentIdentity 绑定原始评论及版本，禁止跨版复用。
func DecryptCommentIdentity(ctx context.Context, codec *securedata.Codec, v entity.WishCommentVersion) (out contentquery.CommentIdentitySnapshot, err error) {
	if v.IdentityMode == nil {
		return out, nil
	}
	var env securedata.Envelope
	if json.Unmarshal(v.IdentityCipher, &env) != nil {
		return out, command.ErrUnavailable
	}
	b, e := codec.Decrypt(ctx, securedata.Binding{Purpose: "wish_comment_identity", ObjectID: v.CommentID, Version: uint64(v.ContentVersion)}, env)
	defer clear(b)
	if e != nil || json.Unmarshal(b, &out) != nil || out.Mode != *v.IdentityMode {
		return out, command.ErrUnavailable
	}
	return out, nil
}

func (s *Service) encryptCommentField(ctx context.Context, purpose, id string, version int64, value any) (json.RawMessage, error) {
	raw, e := json.Marshal(value)
	if e != nil {
		return nil, e
	}
	defer clear(raw)
	env, e := s.codec.Encrypt(ctx, securedata.Binding{Purpose: purpose, ObjectID: id, Version: uint64(version)}, raw)
	if e != nil {
		return nil, e
	}
	return json.Marshal(env)
}

func (s *Service) clearHeldComment(ctx context.Context, db *gorm.DB, token, id string) error {
	var count int64
	if e := db.Table("public.privacy_holds").Where("target_kind='wish_comment' AND target_id=? AND status='active'", id).Count(&count).Error; e != nil || count == 0 {
		return e
	}
	var versions []entity.WishCommentVersion
	if e := db.Where("comment_id=?", id).Find(&versions).Error; e != nil {
		return e
	}
	var rows []map[string]any
	for _, v := range versions {
		b, e := s.encryptCommentField(ctx, "wish_comment_body", id, v.ContentVersion, "")
		if e != nil {
			return e
		}
		i, e := s.encryptCommentField(ctx, "wish_comment_identity", id, v.ContentVersion, contentquery.IdentityInput{Mode: "anonymous"})
		if e != nil {
			return e
		}
		rows = append(rows, map[string]any{"content_version": v.ContentVersion, "body_cipher": b, "identity_cipher": i})
	}
	data, e := json.Marshal(rows)
	if e != nil {
		return e
	}
	key := sha256.Sum256([]byte(token))
	return db.WithContext(ctx).Exec("SELECT public.clear_held_wish_comment(?,?,?::jsonb)", key[:], id, string(data)).Error
}

// CommentIdentityService 让两域共享校验与展示，避免心愿依赖暖评模块。
type CommentIdentityService interface {
	CommentChoices(context.Context, *gorm.DB, string, time.Time) (any, error)
	CommentSnapshot(context.Context, *command.Tx, contentquery.IdentityInput, int64) (contentquery.CommentIdentitySnapshot, error)
	WishCommentIdentity(context.Context, *gorm.DB, string, []byte) (contentquery.PublicCommentIdentity, error)
}
