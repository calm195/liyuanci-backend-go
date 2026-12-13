package entity

import (
	"encoding/json"
	"time"
)

// ContentPublishingPolicy 映射可重复切换的全局发布认证策略。
type ContentPublishingPolicy struct {
	GuideRequiresVerification   bool  `gorm:"column:guide_requires_verification;comment:攻略认证限制" json:"-"`
	ID                          int16 `gorm:"column:id;primaryKey;autoIncrement:false;comment:唯一行或审计引用" json:"-"`
	Version                     int64 `gorm:"column:version;comment:策略版本" json:"-"`
	WhisperRequiresVerification bool  `gorm:"column:whisper_requires_verification;comment:悄悄话认证限制" json:"-"`
	WishRequiresVerification    bool  `gorm:"column:wish_requires_verification;comment:心愿认证限制" json:"-"`
	CommentRequiresVerification bool  `gorm:"column:comment_requires_verification;comment:评论认证限制" json:"-"`
}

// TableName 返回全局策略的数据库表名。
func (ContentPublishingPolicy) TableName() string { return "public.content_publishing_policy" }

// ContentPublishingPolicyAction 保存成功提交的策略前后值和操作者。
type ContentPublishingPolicyAction struct {
	ID      string          `gorm:"column:id;type:uuid;primaryKey;autoIncrement:false;comment:策略写入回执引用" json:"-"`
	Version int64           `gorm:"column:version;comment:策略版本" json:"-"`
	ActorID string          `gorm:"column:actor_id;type:uuid;comment:提交修改的后台账号" json:"-"`
	Before  json.RawMessage `gorm:"column:before;type:jsonb;comment:修改前快照" json:"-"`
	After   json.RawMessage `gorm:"column:after;type:jsonb;comment:修改后快照" json:"-"`
	At      time.Time       `gorm:"column:at;autoCreateTime:false;comment:修改时间" json:"-"`
}

// TableName 返回策略变更的审计表名。
func (ContentPublishingPolicyAction) TableName() string {
	return "public.content_publishing_policy_actions"
}
