package entity

// LearningEntryCategory 映射学习入口所含资料分类。
type LearningEntryCategory struct {
	EntryID    string `gorm:"column:entry_id;comment:所属入口;primaryKey;autoIncrement:false" json:"-"`
	CategoryID string `gorm:"column:category_id;comment:关联分类;primaryKey;autoIncrement:false" json:"-"`
}

// TableName 返回显式业务表名。
func (LearningEntryCategory) TableName() string { return "public.learning_entry_categories" }
