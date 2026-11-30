package entity

// LearningStyleVote 映射学生开课风格评价。
type LearningStyleVote struct {
	OfferingID string  `gorm:"column:offering_id;comment:开课标识;primaryKey;autoIncrement:false" json:"-"`
	AccountID  string  `gorm:"column:account_id;comment:学生标识;primaryKey;autoIncrement:false" json:"-"`
	Style      *string `gorm:"column:style;comment:当前选择，空表示撤销" json:"-"`
	Version    int64   `gorm:"column:version;comment:并发版本" json:"-"`
}

// TableName 返回显式业务表名。
func (LearningStyleVote) TableName() string { return "public.learning_style_votes" }
