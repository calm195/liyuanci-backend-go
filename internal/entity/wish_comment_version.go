package entity

import (
	"encoding/json"
	"time"
)

// WishCommentVersion 保存逐版原稿及审核后的公开正文。
type WishCommentVersion struct {
	CommentExperience bool            `gorm:"column:comment_experience;not null;default:false;comment:本版启用评论展示新规则" json:"-"`
	IdentityMode      *string         `gorm:"column:identity_mode;comment:评论署名档位" json:"-"`
	IdentityCipher    json.RawMessage `gorm:"column:identity_cipher;type:jsonb;comment:署名快照密文" json:"-"`
	DictionaryVersion *int64          `gorm:"column:dictionary_version;comment:标签字典版本" json:"-"`
	NicknameVersion   *int64          `gorm:"column:nickname_version;comment:已审昵称版本" json:"-"`
	PublicIdentity    json.RawMessage `gorm:"column:public_identity;type:jsonb;comment:已审核公开署名" json:"-"`

	VerificationWaiverVersion *int64          `gorm:"column:verification_waiver_version;type:bigint;comment:免认证送审采用的策略版本" json:"-"`
	CommentID                 string          `gorm:"column:comment_id;type:uuid;primaryKey;autoIncrement:false;comment:所属评论" json:"-"`
	ContentVersion            int64           `gorm:"column:content_version;primaryKey;autoIncrement:false;comment:不可变正文版本" json:"-"`
	ContentRegistryID         string          `gorm:"column:content_registry_id;type:uuid;not null;comment:精确内容注册" json:"-"`
	BodyCipher                json.RawMessage `gorm:"column:body_cipher;type:jsonb;not null;comment:原稿信封密文" json:"-"`
	PublicBody                *string         `gorm:"column:public_body;comment:当前经审核的公开正文" json:"-"`
	ReviewTaskID              string          `gorm:"column:review_task_id;type:uuid;not null;comment:本版审核任务" json:"-"`
	CreatedAt                 time.Time       `gorm:"column:created_at;autoCreateTime:false;comment:版本创建时间" json:"-"`
}

// TableName 返回显式业务表名。
func (WishCommentVersion) TableName() string { return "public.wish_comment_versions" }
