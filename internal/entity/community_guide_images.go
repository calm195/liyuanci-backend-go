package entity

import "time"

// CommunityGuideImage 保存带审核状态的配图及三个受权规格。
type CommunityGuideImage struct {
	ID              string     `gorm:"comment:配图标识"`
	OwnerID         string     `gorm:"comment:配图所有者"`
	Media           string     `gorm:"comment:规范化图片媒体类型"`
	Original        []byte     `gorm:"comment:本人上传的规范化原图"`
	Preview         []byte     `gorm:"comment:详情预览规格"`
	Thumbnail       []byte     `gorm:"comment:列表封面规格"`
	Status          string     `gorm:"comment:安全审核结果"`
	ReviewAttempt   *string    `gorm:"comment:当前图片审核预约标识"`
	ReviewTrace     *string    `gorm:"comment:当前微信图片审核任务追踪号"`
	ReviewStartedAt *time.Time `gorm:"comment:当前图片审核预约时间"`
	CreatedAt       time.Time  `gorm:"autoCreateTime:false;comment:上传受理时刻"`
}

// TableName 返回攻略配图表名。
func (CommunityGuideImage) TableName() string { return "public.community_guide_images" }
