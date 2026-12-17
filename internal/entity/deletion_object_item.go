package entity

import "time"

// DeletionObjectItem 记录单个对象的清理租约和核验时间，不持有可读的对象键。
type DeletionObjectItem struct {
	JobID        string     `gorm:"type:uuid;primaryKey;comment:所属注销任务"`
	ItemHash     []byte     `gorm:"primaryKey;comment:任务内对象及版本的认证摘要"`
	AvailableAt  time.Time  `gorm:"comment:最早可清理时间"`
	LeaseVersion int64      `gorm:"comment:认领代次"`
	LeaseUntil   *time.Time `gorm:"comment:清理租约截止时间"`
	VerifiedAt   *time.Time `gorm:"comment:对象不存在的核验时间"`
}

// TableName 返回清理明细的业务表。
func (DeletionObjectItem) TableName() string { return "public.deletion_object_items" }
