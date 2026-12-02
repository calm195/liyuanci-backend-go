package entity

// ContentHashtagBackfill 是尚未核对的存量公开内容引用。
type ContentHashtagBackfill struct {
	Family   string `gorm:"column:family;primaryKey;type:text;comment:来源族"`
	TargetID string `gorm:"column:target_id;primaryKey;type:uuid;comment:来源标识"`
}

// TableName 返回标签回填引用表。
func (ContentHashtagBackfill) TableName() string { return "public.content_hashtag_backfill" }
