package entity

import "time"

// CollectionEvent 保存活动当前公开状态、渠道和服务端受理时间。
type CollectionEvent struct {
	ID          string    `gorm:"comment:活动稳定标识"`
	Title       string    `gorm:"comment:活动标题"`
	Intro       string    `gorm:"comment:活动纯文字说明"`
	Mode        string    `gorm:"comment:站内稿件、外部页面或仅说明"`
	OpensAt     time.Time `gorm:"comment:含边界的服务端开启时刻"`
	ClosesAt    time.Time `gorm:"comment:不含边界的服务端关闭时刻"`
	ExternalURL string    `gorm:"comment:当前外部渠道网址"`
	Published   bool      `gorm:"comment:活动是否允许公开直达"`
	Deleted     bool      `gorm:"comment:已删除不再收件或公开，保留既有投稿与回执"`
	Version     int64     `gorm:"comment:活动配置乐观版本"`
}

// TableName 返回活动配置表名。
func (CollectionEvent) TableName() string { return "public.collection_events" }
