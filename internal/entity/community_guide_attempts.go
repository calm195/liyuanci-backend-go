package entity

import "time"

// CommunityGuideAttempt 保存不可覆盖的这一次送审正文和处理状态。
type CommunityGuideAttempt struct {
	ID            string     `gorm:"comment:审核任务标识"`
	GuideID       string     `gorm:"comment:攻略稳定标识"`
	Revision      int64      `gorm:"comment:快照内容代次"`
	Version       int64      `gorm:"comment:审核任务写入版本"`
	Title         string     `gorm:"comment:送审标题"`
	Body          string     `gorm:"comment:送审正文"`
	Category      string     `gorm:"comment:送审分类"`
	ImageIDs      []string   `gorm:"serializer:json;type:jsonb;comment:送审图片顺序"`
	Status        string     `gorm:"comment:当前审核状态"`
	PolicyVersion *int64     `gorm:"comment:未认证作者受理时适用的策略版本"`
	Reason        string     `gorm:"comment:对作者可读的驳回理由"`
	SubmittedAt   time.Time  `gorm:"comment:送审受理时刻"`
	DecidedAt     *time.Time `gorm:"comment:审核处理时刻"`
	DecidedBy     *string    `gorm:"comment:处理运营人员"`
}

// TableName 返回攻略快照表名。
func (CommunityGuideAttempt) TableName() string { return "public.community_guide_attempts" }
