package entity

import "time"

// ContentHashtag 将精确标签关联到一个来源的当前已审版本。
type ContentHashtag struct {
	TagKey         string    `gorm:"column:tag_key;primaryKey;type:text;comment:规范化标签键"`
	Kind           string    `gorm:"column:kind;primaryKey;type:text;comment:来源类型"`
	TargetID       string    `gorm:"column:target_id;primaryKey;type:uuid;comment:内容标识"`
	ContentVersion int64     `gorm:"column:content_version;comment:正文版本"`
	TitleVersion   int64     `gorm:"column:title_version;comment:标题版本"`
	PublishedAt    time.Time `gorm:"column:published_at;comment:当前公开时间"`
}

// TableName 返回公开标签候选表。
func (ContentHashtag) TableName() string { return "public.content_hashtags" }
