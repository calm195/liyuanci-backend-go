package command

import (
	"context"
	"errors"

	"gorm.io/gorm"
)

// ErrPosterDisabled 只禁止新取码，不影响原生转发和旧引用解析。
var ErrPosterDisabled = errors.New("该类分享海报已关闭")

type posterKey struct{}

// PosterVersion 标识一次取码所依据的公开快照。
type PosterVersion struct {
	Revision int64
	Content  int64
}

// WithPosterVersion 在请求边界传入客户端核对过的版本，旧客户端无此值。
func WithPosterVersion(ctx context.Context, expected PosterVersion) context.Context {
	return context.WithValue(ctx, posterKey{}, expected)
}

// PosterSnapshot 在授权和内容检查所在的快照核对已发布配置。无发布记录使用内置版，配置缺失则停止取码。
func PosterSnapshot(ctx context.Context, db *gorm.DB, kind string, content int64) (PosterVersion, error) {
	var row struct {
		Revision int64
		Enabled  *bool
	}
	result := db.WithContext(ctx).Raw(`SELECT coalesce(s.live_revision,0) AS revision,
 CASE WHEN s.live_revision IS NULL THEN true ELSE (r.config->'posters'->>?)::boolean END AS enabled
 FROM public.share_config_state s LEFT JOIN public.share_config_releases r ON r.revision=s.live_revision
 WHERE s.id='77000000-0000-4000-8000-000000000001'`, kind).Scan(&row)
	if result.Error != nil || result.RowsAffected != 1 || row.Enabled == nil {
		return PosterVersion{}, ErrUnavailable
	}
	if !*row.Enabled {
		return PosterVersion{}, ErrPosterDisabled
	}
	v := PosterVersion{Revision: row.Revision, Content: content}
	if expected, ok := ctx.Value(posterKey{}).(PosterVersion); ok && expected != v {
		return PosterVersion{}, ErrVersionConflict
	}
	return v, nil
}
