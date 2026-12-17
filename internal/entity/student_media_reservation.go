package entity

import "time"

// StudentMediaReservation 记录本人直传临时对象的归属，不保留票据和原文件名。
type StudentMediaReservation struct {
	ID          string    `gorm:"type:text;primaryKey;comment:临时对象摘要" json:"-"`
	OwnerID     string    `gorm:"type:uuid;not null;comment:学生账号" json:"-"`
	Purpose     string    `gorm:"type:text;not null;comment:上传用途" json:"-"`
	UploadUntil time.Time `gorm:"not null;comment:写入授权截止时间" json:"-"`
}

// TableName 指定学生直传预约表。
func (StudentMediaReservation) TableName() string { return "public.student_media_reservations" }
