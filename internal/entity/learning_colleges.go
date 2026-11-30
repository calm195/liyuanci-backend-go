package entity

// LearningCollege 映射学院名录。
type LearningCollege struct {
	ID      string `gorm:"column:id;comment:稳定标识;primaryKey;autoIncrement:false" json:"-"`
	Name    string `gorm:"column:name;comment:展示名称" json:"-"`
	Enabled bool   `gorm:"column:enabled;comment:是否启用" json:"-"`
	Version int64  `gorm:"column:version;comment:并发版本" json:"-"`
}

// TableName 返回显式业务表名。
func (LearningCollege) TableName() string { return "public.learning_colleges" }
