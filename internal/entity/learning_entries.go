package entity

import "encoding/json"

// LearningEntry 映射学习专题及快捷分区。
type LearningEntry struct {
	ID         string          `gorm:"column:id;comment:稳定标识;primaryKey;autoIncrement:false" json:"-"`
	Name       string          `gorm:"column:name;comment:展示名称" json:"-"`
	Code       string          `gorm:"column:code;comment:固定入口代码" json:"-"`
	GroupCode  string          `gorm:"column:group_code;comment:所属分组" json:"-"`
	EntryType  string          `gorm:"column:entry_type;comment:入口类型" json:"-"`
	SortOrder  int             `gorm:"column:sort_order;comment:排序" json:"-"`
	DraftGuide json.RawMessage `gorm:"column:draft_guide;comment:编辑中的指南" json:"-"`
	Guide      json.RawMessage `gorm:"column:guide;comment:已发布指南" json:"-"`
	Enabled    bool            `gorm:"column:enabled;comment:是否启用" json:"-"`
	Version    int64           `gorm:"column:version;comment:并发版本" json:"-"`
}

// TableName 返回显式业务表名。
func (LearningEntry) TableName() string { return "public.learning_entries" }
