package entity

import "time"

// CommunityGuideLike 保存当前有效的单人点赞及其生效时间。
type CommunityGuideLike struct {
	GuideID   string    `gorm:"primaryKey;comment:所赞攻略"`
	AccountID string    `gorm:"primaryKey;comment:点赞账号"`
	CreatedAt time.Time `gorm:"autoCreateTime:false;comment:本次点赞激活时刻"`
}

// TableName 返回攻略点赞表名。
func (CommunityGuideLike) TableName() string { return "public.community_guide_likes" }
