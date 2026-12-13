package entity

// CommunityHomeBanner 保存首页运营图与唯一跳转目标。
type CommunityHomeBanner struct {
	ID           string `gorm:"comment:轮播项稳定标识"`
	Title        string `gorm:"comment:首页轮播标题"`
	ImageAssetID string `gorm:"comment:已审核的具体图片版本标识"`
	Kind         string `gorm:"comment:活动、公众号文章或公众号主页"`
	TargetValue  string `gorm:"comment:当前目标对应的单一值"`
	Position     int    `gorm:"comment:在运营图序列中的排序值"`
	Online       bool   `gorm:"comment:运营项是否允许展示"`
	Version      int64  `gorm:"comment:轮播配置乐观版本"`
	Deleted      bool   `gorm:"comment:下线后移除轮播的标记"`
}

// TableName 返回首页轮播表名。
func (CommunityHomeBanner) TableName() string { return "public.community_home_banners" }
