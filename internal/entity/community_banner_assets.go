package entity

import "time"

// CommunityBannerAsset 保存素材目录与最新可选图片。
type CommunityBannerAsset struct {
	ID             string    `gorm:"comment:素材稳定标识"`
	Title          string    `gorm:"comment:素材目录名称"`
	Version        int64     `gorm:"comment:目录修改乐观版本"`
	CurrentImageID string    `gorm:"comment:默认选用的最近审核通过图片版本"`
	CreatedAt      time.Time `gorm:"comment:素材创建时刻"`
	Deleted        bool      `gorm:"comment:是否已从目录移除"`
}

// TableName 返回首页素材目录表名。
func (CommunityBannerAsset) TableName() string { return "public.community_banner_assets" }
