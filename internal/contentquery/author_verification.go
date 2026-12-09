package contentquery

import "context"

type authorVerificationBadgeKey struct{}

// AuthorVerificationBadgeHeader 让新版小程序显式接受新增的公开标识。
const AuthorVerificationBadgeHeader = "X-Author-Verification-Version"

// WithAuthorVerificationBadge 记录客户端是否支持作者认证标识。
func WithAuthorVerificationBadge(ctx context.Context, supported bool) context.Context {
	return context.WithValue(ctx, authorVerificationBadgeKey{}, supported)
}

// ShowUnverifiedAuthor 只投影是否未通过认证，不公开审核阶段或认证材料。
func ShowUnverifiedAuthor(ctx context.Context, verified bool) bool {
	supported, _ := ctx.Value(authorVerificationBadgeKey{}).(bool)
	return supported && !verified
}
