package entity

import "time"

// CommunityBannerAssetImage 插入后保持图片版本与对象引用不变。
type CommunityBannerAssetImage struct {
	ID            string    `gorm:"comment:图片版本标识"`
	AssetID       string    `gorm:"comment:所属素材目录标识"`
	ObjectKey     *string   `gorm:"comment:私有图片对象名，预置图片为空"`
	ObjectVersion *string   `gorm:"comment:已审核对象的不可变版本"`
	MediaType     string    `gorm:"comment:图片实际媒体类型"`
	CreatedAt     time.Time `gorm:"comment:图片版本创建时刻"`
}

// TableName 返回轮播图片版本表名。
func (CommunityBannerAssetImage) TableName() string { return "public.community_banner_asset_images" }
