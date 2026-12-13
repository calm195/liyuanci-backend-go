package entity

import "time"

// CommunityGuide 保存作者当前草稿和稳定攻略的已审核版本指针。
type CommunityGuide struct {
	ID                    string     `gorm:"comment:攻略标识"`
	OwnerID               string     `gorm:"comment:作者账号"`
	Version               int64      `gorm:"comment:作者及运营写入代次"`
	Title                 string     `gorm:"comment:当前草稿标题"`
	Body                  string     `gorm:"comment:当前草稿正文"`
	Category              string     `gorm:"comment:当前草稿分类"`
	ImageIDs              []string   `gorm:"serializer:json;type:jsonb;comment:草稿配图顺序"`
	Status                string     `gorm:"comment:作者当前稿件状态"`
	ActiveAttempt         *string    `gorm:"comment:最近一次审核尝试标识"`
	PublicAttempt         *string    `gorm:"comment:当前公开的审核快照标识"`
	FirstPublishedAt      *time.Time `gorm:"comment:首次公开时刻"`
	UpdatedAt             time.Time  `gorm:"autoUpdateTime:false;comment:最近稿件操作时刻"`
	Hidden                bool       `gorm:"comment:运营是否下架整篇"`
	Recommended           bool       `gorm:"comment:人工推荐标志"`
	RecommendationVersion int64      `gorm:"comment:人工推荐状态写入版本"`
}

// TableName 返回攻略表名。
func (CommunityGuide) TableName() string { return "public.community_guides" }
