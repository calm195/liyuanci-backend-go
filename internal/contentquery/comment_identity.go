package contentquery

// IdentityInput 是评论三档共用输入。
type IdentityInput = CommentIdentityInput

// CommentTags 在心愿和暖评间共享字段结构。
type CommentTags struct {
	Campus string `json:"campus,omitempty"`
	Grade  string `json:"grade,omitempty"`
	Gender string `json:"gender,omitempty"`
}

// TaskBoxTagState 在内部区分隐藏与失效，不返回个人资料昵称或投递记录。
type TaskBoxTagState struct {
	Tags   CommentTags
	Hidden bool
}

// CommentIdentityInput 在心愿和暖评间共享字段结构。
type CommentIdentityInput struct {
	Mode              string       `json:"mode"`
	Tags              *CommentTags `json:"tags,omitempty"`
	DictionaryVersion *int64       `json:"dictionary_version,omitempty"`
	NicknameVersion   *int64       `json:"nickname_version,omitempty"`
}

// CommentIdentitySnapshot 在心愿和暖评间共享字段结构。
type CommentIdentitySnapshot struct {
	IdentityInput
	ProfileNickname string `json:"profile_nickname,omitempty"`
}

// PublicCommentIdentity 在心愿和暖评间共享字段结构。
type PublicCommentIdentity struct {
	Mode     string       `json:"mode"`
	Label    string       `json:"label"`
	Tags     *CommentTags `json:"tags"`
	IsAuthor bool         `json:"is_author"`
}
