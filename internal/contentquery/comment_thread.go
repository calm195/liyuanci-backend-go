package contentquery

import (
	"context"
	"strconv"
)

// CommentThread 按同一快照核对根与首批回复，不附带本人审核结果。
type CommentThread[T any] struct {
	ParentContentVersion int64  `json:"parent_content_version,omitempty"`
	Root                 T      `json:"root"`
	Replies              []T    `json:"replies"`
	RepliesAfterCursor   string `json:"replies_after_cursor,omitempty"`
}

type expectedCommentVersion struct{}

// WithExpectedCommentVersion 将本次受理的正文版本传入定位事务。
func WithExpectedCommentVersion(ctx context.Context, version int64) context.Context {
	return context.WithValue(ctx, expectedCommentVersion{}, version)
}

// MatchesCommentVersion 旧协议没有版本，仍按评论 ID 定位。
func MatchesCommentVersion(ctx context.Context, current int64) bool {
	expected, ok := ctx.Value(expectedCommentVersion{}).(int64)
	return !ok || expected == current
}

// CommentScope 只为新版公共分页绑定父正文版本，保留原客户端的游标签名范围。
func CommentScope(scope string, parentVersion int64, versioned bool) string {
	if !versioned {
		return scope
	}
	return scope + "/parent/" + strconv.FormatInt(parentVersion, 10)
}
