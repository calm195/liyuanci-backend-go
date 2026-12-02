package contentquery

import "context"

type legacyNoticeKey struct{}

// WithNoticeVersion 由公开 HTTP 入口标记旧协议；后台和领域内部使用完整涉校分类。
func WithNoticeVersion(ctx context.Context, supportsSeparateNotice bool) context.Context {
	return context.WithValue(ctx, legacyNoticeKey{}, !supportsSeparateNotice)
}

// PublicSchoolRelated 适配把涉校分类直接解释为提示的旧客户端。
func PublicSchoolRelated(ctx context.Context, classified, hasNotice bool) bool {
	legacy, _ := ctx.Value(legacyNoticeKey{}).(bool)
	return classified && (!legacy || hasNotice)
}
