package entity

// LearningOffering 映射教师当前开课安排。
type LearningOffering struct {
	ID             string  `gorm:"column:id;comment:稳定标识;primaryKey;autoIncrement:false" json:"-"`
	TeacherID      string  `gorm:"column:teacher_id;comment:任课教师" json:"-"`
	CourseID       string  `gorm:"column:course_id;comment:所属课程" json:"-"`
	Style          *string `gorm:"column:style;comment:运营登记风格" json:"-"`
	ClassroomWeeks *int    `gorm:"column:classroom_weeks;comment:课室周数" json:"-"`
	LabWeeks       *int    `gorm:"column:lab_weeks;comment:实验周数" json:"-"`
	Regular        *int    `gorm:"column:regular;comment:平时占比" json:"-"`
	Exam           *int    `gorm:"column:exam;comment:考试占比" json:"-"`
	Paper          *int    `gorm:"column:paper;comment:论文占比" json:"-"`
	Lab            *int    `gorm:"column:lab;comment:实验占比" json:"-"`
	Enabled        bool    `gorm:"column:enabled;comment:是否启用" json:"-"`
	Version        int64   `gorm:"column:version;comment:并发版本" json:"-"`
}

// TableName 返回显式业务表名。
func (LearningOffering) TableName() string { return "public.learning_offerings" }
