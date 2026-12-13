package entity

import "time"

// ContentVisibilityAction 保存运营可见性写命令的事务审计和最小回执。
type ContentVisibilityAction struct {
	ID             string    `gorm:"column:id;type:uuid;primaryKey;autoIncrement:false;comment:操作标识" json:"-"`
	TargetKind     string    `gorm:"column:target_kind;type:text;not null;comment:心愿或悄悄话" json:"-"`
	TargetID       string    `gorm:"column:target_id;type:uuid;not null;comment:内容标识" json:"-"`
	ActorID        string    `gorm:"column:actor_id;type:uuid;not null;comment:执行操作的后台账号" json:"-"`
	PreviousHidden bool      `gorm:"column:previous_hidden;type:boolean;not null;comment:操作前隐藏状态" json:"-"`
	Hidden         bool      `gorm:"column:hidden;type:boolean;not null;comment:操作后隐藏状态" json:"-"`
	Revision       int64     `gorm:"column:revision;type:bigint;not null;comment:操作后采用的可见性版本" json:"-"`
	Reason         string    `gorm:"column:reason;type:text;not null;comment:操作理由" json:"-"`
	RequestID      string    `gorm:"column:request_id;type:text;not null;comment:请求技术标识" json:"-"`
	At             time.Time `gorm:"column:at;type:timestamptz;not null;comment:操作记录时间" json:"-"`
}

// TableName 返回显式 schema 与表名。
func (ContentVisibilityAction) TableName() string { return "public.content_visibility_actions" }
