package entity

// LearningStyleIntent 映射本人开课风格选择的操作顺序。
type LearningStyleIntent struct {
	AccountID string `gorm:"column:account_id;comment:选择账号;primaryKey;autoIncrement:false" json:"-"`
	TeacherID string `gorm:"column:teacher_id;comment:授课教师;primaryKey;autoIncrement:false" json:"-"`
	CourseID  string `gorm:"column:course_id;comment:授课课程;primaryKey;autoIncrement:false" json:"-"`
	Seq       int64  `gorm:"column:seq;comment:最后确认的本人操作序号" json:"-"`
}

// TableName 返回显式业务表名。
func (LearningStyleIntent) TableName() string { return "public.learning_style_intents" }
