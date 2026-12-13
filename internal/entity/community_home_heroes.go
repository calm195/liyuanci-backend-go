package entity

// CommunityHomeHero 保存首页固定首图的当前发布配置。
type CommunityHomeHero struct {
	ID           string  `gorm:"comment:固定首图单例及命令标识"`
	Version      int64   `gorm:"comment:发布或恢复默认的乐观版本"`
	ImageAssetID *string `gorm:"comment:自定义图片版本，空值表示包内默认"`
	Kicker       string  `gorm:"comment:首图引导文字"`
	Title        string  `gorm:"comment:首图主标题"`
	Subtitle     string  `gorm:"comment:首图副标题"`
	CropX        float64 `gorm:"comment:首图裁切缩放原点横向百分比"`
	CropY        float64 `gorm:"comment:首图裁切缩放原点纵向百分比"`
	CropScale    float64 `gorm:"comment:首图在满幅裁切后的等比缩放量"`
}

// TableName 返回固定首图表名。
func (CommunityHomeHero) TableName() string { return "public.community_home_heroes" }
