package contentquery

// CommentLocation 定位本人最近受理的评论，未公开时只返回状态。
type CommentLocation[T any] struct {
	ParentContentVersion int64  `json:"parent_content_version,omitempty"`
	State                string `json:"state"`
	Section              string `json:"section,omitempty"`
	RootID               string `json:"root_id,omitempty"`
	TargetID             string `json:"target_id,omitempty"`
	Root                 *T     `json:"root,omitempty"`
	Replies              []T    `json:"replies,omitempty"`
	BeforeCursor         string `json:"before_cursor,omitempty"`
	AfterCursor          string `json:"after_cursor,omitempty"`
	RepliesBeforeCursor  string `json:"replies_before_cursor,omitempty"`
	RepliesAfterCursor   string `json:"replies_after_cursor,omitempty"`
}
