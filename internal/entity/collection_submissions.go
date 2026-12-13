package entity

import "time"

// CollectionSubmission 保存稿件正文、受理事实以及当前处理进度。
type CollectionSubmission struct {
	ID                 string    `gorm:"comment:稿件稳定标识"`
	EventID            string    `gorm:"comment:所属征集活动"`
	AccountID          string    `gorm:"comment:投稿人内部账号"`
	ReceiptNo          string    `gorm:"comment:全局唯一且不可变的受理编号"`
	AcceptedAt         time.Time `gorm:"comment:首次受理时刻"`
	EventTitleAtAccept string    `gorm:"comment:首次受理时的活动标题"`
	Title              string    `gorm:"comment:本人及有权运营可读的稿件标题"`
	Body               string    `gorm:"comment:本人及有权运营可读的稿件正文"`
	Status             string    `gorm:"comment:当前运营处理状态"`
	Version            int64     `gorm:"comment:运营处理乐观版本"`
}

// TableName 返回活动稿件表名。
func (CollectionSubmission) TableName() string { return "public.collection_submissions" }
