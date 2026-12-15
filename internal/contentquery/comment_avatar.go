package contentquery

import (
	"context"
	"net/url"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

type avatarContextKey struct{}

// AvatarSigner 只给已安装的本人头像签发短效读取地址。
type AvatarSigner interface {
	AvatarURL(context.Context, string) (string, error)
}

// WithAvatarSigner 通过请求作用域为三个领域注入受控签名器。
func WithAvatarSigner(ctx context.Context, signer AvatarSigner) context.Context {
	if signer == nil {
		return ctx
	}
	return context.WithValue(ctx, avatarContextKey{}, signer)
}

type avatarKeys struct{}

// WithCommentAuthors 在当前读取快照批量核对头像安装状态，仅在行可见且该发言已启用时签名。
func WithCommentAuthors[T any](ctx context.Context, db *gorm.DB, rows []T, author func(T) string) context.Context {
	if !command.CommentExperience(ctx) || ctx.Value(avatarContextKey{}) == nil || len(rows) == 0 {
		return ctx
	}
	keys := map[string]string{}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		id := author(row)
		if _, ok := keys[id]; id != "" && !ok {
			ids = append(ids, id)
			keys[id] = ""
		}
	}
	if len(ids) > 0 {
		var avatars []struct{ OwnerID, ObjectKey string }
		res := db.WithContext(ctx).Raw(`SELECT v.owner_id,v.object_key FROM public.accounts a
 JOIN public.account_avatars v ON v.id=a.avatar_id AND v.owner_id=a.id
 WHERE a.id IN ? AND a.lifecycle='active' AND v.installed_at IS NOT NULL AND v.removed_at IS NULL AND v.cleanup_started_at IS NULL`, ids).Scan(&avatars)
		if res.Error == nil {
			for _, avatar := range avatars {
				keys[avatar.OwnerID] = avatar.ObjectKey
			}
		}
	}
	return context.WithValue(ctx, avatarKeys{}, keys)
}

// CommentAvatar 不读取历史外部地址，归属或签名不可确认时返回空。
func CommentAvatar(ctx context.Context, db *gorm.DB, owner string, enabled bool) string {
	signer, _ := ctx.Value(avatarContextKey{}).(AvatarSigner)
	if !enabled || !command.CommentExperience(ctx) || signer == nil || owner == "" {
		return ""
	}
	keys, _ := ctx.Value(avatarKeys{}).(map[string]string)
	key, ok := keys[owner]
	if !ok {
		ctx = WithCommentAuthors(ctx, db, []string{owner}, func(id string) string { return id })
		keys, _ = ctx.Value(avatarKeys{}).(map[string]string)
		key = keys[owner]
	}
	if key == "" {
		return ""
	}
	value, err := signer.AvatarURL(ctx, key)
	if err != nil {
		return ""
	}
	u, err := url.Parse(value)
	if err != nil || u.User != nil || !(u.Scheme == "https" && u.Host != "" || u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1") || u.Host == "" && u.Scheme == "" && len(u.Path) > 8 && u.Path[:8] == "/api/v1/") {
		return ""
	}
	return value
}
