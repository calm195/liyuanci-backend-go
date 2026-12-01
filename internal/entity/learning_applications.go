package entity

import (
	"encoding/json"
	"time"
)

// LearningApplication 映射学习目录学生申请。
type LearningApplication struct {
	ID          string          `gorm:"column:id;comment:申请标识;primaryKey;autoIncrement:false" json:"-"`
	ApplicantID string          `gorm:"column:applicant_id;comment:申请账号" json:"-"`
	Kind        string          `gorm:"column:kind;comment:申请类型" json:"-"`
	Status      string          `gorm:"column:status;comment:处理状态" json:"-"`
	Version     int64           `gorm:"column:version;comment:申请版本" json:"-"`
	Facts       json.RawMessage `gorm:"column:facts;comment:结构化申请事实与提交时引用名称" json:"-"`
	CollegeID   *string         `gorm:"column:college_id;comment:教师申请的学院" json:"-"`
	TeacherID   *string         `gorm:"column:teacher_id;comment:任课教师" json:"-"`
	CourseID    *string         `gorm:"column:course_id;comment:任课课程" json:"-"`

	OfferingID     *string         `gorm:"column:offering_id;comment:补充教学信息时锁定的原开课" json:"-"`
	CreditDecision json.RawMessage `gorm:"column:credit_decision;comment:审核采纳学分前的正式值及实际修改字段" json:"-"`
	SourceCipher   json.RawMessage `gorm:"column:source_cipher;comment:学生提交文本原文密文" json:"-"`
	ResubmitsID    *string         `gorm:"column:resubmits_id;comment:所重提的原申请" json:"-"`
	VoteChoice     *string         `gorm:"column:vote_choice;comment:申请人此次选择" json:"-"`
	VoteState      string          `gorm:"column:vote_state;comment:申请投票处理状态" json:"-"`
	VoteSeq        int64           `gorm:"column:vote_seq;comment:此次本人操作序号" json:"-"`
	SubmittedAt    time.Time       `gorm:"column:submitted_at;comment:提交时间" json:"-"`
	SubmitKey      []byte          `gorm:"column:submit_key;comment:提交幂等键摘要" json:"-"`
	SubmitHash     []byte          `gorm:"column:submit_hash;comment:规范提交摘要" json:"-"`
	DecidedAt      *time.Time      `gorm:"column:decided_at;comment:决定时间" json:"-"`
	ReviewerID     *string         `gorm:"column:reviewer_id;comment:审核人员" json:"-"`
	DecisionKey    []byte          `gorm:"column:decision_key;comment:本次审核幂等键摘要" json:"-"`
	DecisionHash   []byte          `gorm:"column:decision_hash;comment:审核请求摘要" json:"-"`

	ReasonCipher    json.RawMessage `gorm:"column:reason_cipher;comment:私有驳回原因密文" json:"-"`
	Outcome         *string         `gorm:"column:outcome;comment:收录方式" json:"-"`
	TargetID        *string         `gorm:"column:target_id;comment:已收录对象标识" json:"-"`
	FilledFields    json.RawMessage `gorm:"column:filled_fields;comment:实际补齐的教学字段" json:"-"`
	TextReviewState string          `gorm:"column:text_review_state;comment:微信文本人工复核状态" json:"-"`
	TextReviewerID  *string         `gorm:"column:text_reviewer_id;comment:文本复核人" json:"-"`
	TextReviewedAt  *time.Time      `gorm:"column:text_reviewed_at;comment:文本人工复核时间" json:"-"`
	TextReviewKey   []byte          `gorm:"column:text_review_key;comment:文本复核幂等键摘要" json:"-"`
	TextReviewHash  []byte          `gorm:"column:text_review_hash;comment:文本复核请求摘要" json:"-"`
}

// TableName 返回显式业务表名。
func (LearningApplication) TableName() string { return "public.learning_applications" }
