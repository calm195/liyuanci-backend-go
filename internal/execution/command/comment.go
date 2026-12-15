package command

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
)

type commentKey struct{}
type commentSaveKey struct{}

// WithCommentExperience 表明本次请求可解析新版评论响应。
func WithCommentExperience(ctx context.Context) context.Context {
	return context.WithValue(ctx, commentKey{}, true)
}

// CommentExperience 仅选择协议，不改变访问权。
func CommentExperience(ctx context.Context) bool { return ctx.Value(commentKey{}) == true }

// WithCommentSave 仅供新版学生发言入口在校验请求结构后设置。
func WithCommentSave(ctx context.Context, probe bool) context.Context {
	return context.WithValue(WithCommentExperience(ctx), commentSaveKey{}, probe)
}

func isCommentSave(ctx context.Context) bool { return ctx.Value(commentSaveKey{}) != nil }

func isCommentProbe(ctx context.Context) bool { return ctx.Value(commentSaveKey{}) == true }

// ErrCommentNotAccepted 表示原键已在单独提交的事务中封闭。
var ErrCommentNotAccepted = errors.New("评论命令未受理")

// checkCommentSeal 与普通写入共用发言人锁。只有事务提交成功才可向本人声明未受理。
func checkCommentSeal(ctx context.Context, db *gorm.DB, actor, scope string, key, digest []byte) (bool, error) {
	var rows []entity.CommentSeal
	sum := sha256.Sum256([]byte(scope))
	erased := "erased:" + hex.EncodeToString(sum[:])
	if err := db.Where("actor_id=? AND command_kind IN ? AND key_hash=?", actor, []string{scope, erased}, key).Find(&rows).Error; err != nil {
		return false, err
	}
	if len(rows) > 1 || len(rows) == 1 && rows[0].CommandKind == erased {
		return false, ErrNotFound
	}
	if len(rows) > 0 {
		if !bytes.Equal(rows[0].RequestHash, digest) {
			return false, ErrIdempotencyConflict
		}
		return true, nil
	}
	if !isCommentProbe(ctx) {
		return false, nil
	}
	return true, db.Create(&entity.CommentSeal{ActorID: actor, CommandKind: scope, KeyHash: key, RequestHash: digest}).Error
}

// ErrCommentProfileConflict 提醒本人资料已经变化，须重读候选。
var ErrCommentProfileConflict = errors.New("评论资料版本已改变")
