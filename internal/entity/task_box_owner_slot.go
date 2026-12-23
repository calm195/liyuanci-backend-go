package entity

// TaskBoxOwnerSlot 使用期次和愿主串行控制发起资格。
type TaskBoxOwnerSlot struct {
	EventID string `gorm:"column:event_id;type:uuid;primaryKey;autoIncrement:false;comment:活动期次"`
	OwnerID string `gorm:"column:owner_id;type:uuid;primaryKey;autoIncrement:false;comment:发起账号"`
	WishID  string `gorm:"column:wish_id;type:uuid;not null;unique;comment:当前任务盒心愿"`
}

// TableName 绑定任务盒占位表。
func (TaskBoxOwnerSlot) TableName() string { return "public.task_box_owner_slots" }
