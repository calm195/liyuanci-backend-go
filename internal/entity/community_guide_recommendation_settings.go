package entity

// CommunityGuideRecommendationSetting 保存首页攻略条数。
type CommunityGuideRecommendationSetting struct {
	ID           int16 `gorm:"primaryKey;autoIncrement:false;comment:全局配置单例"`
	DisplayCount int   `gorm:"comment:首页攻略展示数量"`
	Version      int64 `gorm:"comment:配置写入版本"`
}

// TableName 返回攻略推荐配置表名。
func (CommunityGuideRecommendationSetting) TableName() string {
	return "public.community_guide_recommendation_settings"
}
