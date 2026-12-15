package contentquery

// IdentityInput 是评论三档共用输入。
type IdentityInput = CommentIdentityInput

// CommentTags 在心愿和暖评间共享字段结构。
type CommentTags struct {
	Campus string `json:"campus,omitempty"`
	Grade  string `json:"grade,omitempty"`
	Gender string `json:"gender,omitempty"`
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
