package entity

import (
	"encoding/json"
	"time"
)

// CollectionConfigurationAction 保留已提交的活动与轮播配置快照。
type CollectionConfigurationAction struct {
	ID         string          `gorm:"comment:配置操作标识"`
	AdminID    string          `gorm:"comment:配置操作者"`
	TargetKind string          `gorm:"comment:配置对象类型"`
	TargetID   string          `gorm:"comment:配置对象稳定标识"`
	Before     json.RawMessage `gorm:"comment:修改前的配置快照，首次建立为空"`
	After      json.RawMessage `gorm:"comment:已提交的配置快照"`
	ChangedAt  time.Time       `gorm:"comment:配置提交时刻"`
}

// TableName 返回活动配置审计表名。
func (CollectionConfigurationAction) TableName() string {
	return "public.collection_configuration_actions"
}
