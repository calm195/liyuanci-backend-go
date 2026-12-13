package entity

import "time"

// CollectionSubmissionAction 保存稿件状态的单次更正。
type CollectionSubmissionAction struct {
	ID           string    `gorm:"comment:处理动作标识"`
	SubmissionID string    `gorm:"comment:被处理稿件标识"`
	AdminID      string    `gorm:"comment:处理运营人员"`
	FromStatus   string    `gorm:"comment:变更前的状态"`
	ToStatus     string    `gorm:"comment:变更后的状态"`
	ChangedAt    time.Time `gorm:"comment:状态变更提交时刻"`
	Version      int64     `gorm:"comment:状态变更后的稿件版本"`
}

// TableName 返回稿件处理历史表名。
func (CollectionSubmissionAction) TableName() string { return "public.collection_submission_actions" }
