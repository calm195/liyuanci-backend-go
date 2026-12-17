package entity

import (
	"encoding/json"
	"time"
)

// LearningCourseCommentKind 是课程短评的内容登记及举报目标类型。
const LearningCourseCommentKind = "learning_course_comment"

// LearningCourseComment 映射按课程隔离的匿名课程短评。
type LearningCourseComment struct {
	ID                string          `gorm:"column:id;type:uuid;primaryKey;autoIncrement:false;comment:评论随机标识" json:"-"`
	CourseID          string          `gorm:"column:course_id;type:uuid;not null;comment:不可更换的课程" json:"-"`
	AuthorID          string          `gorm:"column:author_id;type:uuid;not null;comment:私有作者引用" json:"-"`
	PreviousCommentID *string         `gorm:"column:previous_comment_id;type:uuid;comment:驳回重提的先前评论" json:"-"`
	BodyCipher        json.RawMessage `gorm:"column:body_cipher;type:jsonb;not null;comment:与正文版本绑定的密文" json:"-"`
	Status            string          `gorm:"column:status;type:text;not null;comment:评论当前业务状态" json:"-"`
	Reason            string          `gorm:"column:reason;type:text;not null;default:'';comment:本人可见处理原因" json:"-"`
	Version           int64           `gorm:"column:version;not null;default:1;comment:业务状态版本" json:"-"`
	CreatedAt         time.Time       `gorm:"column:created_at;type:timestamptz;not null;default:CURRENT_TIMESTAMP;autoCreateTime:false;autoUpdateTime:false;comment:提交时间" json:"-"`
	PublishedAt       *time.Time      `gorm:"column:published_at;type:timestamptz;comment:首次公开时间" json:"-"`
}

// TableName 定位专用评论表。
func (LearningCourseComment) TableName() string { return "public.learning_course_comments" }
