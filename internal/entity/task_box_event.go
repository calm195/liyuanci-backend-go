package entity

import (
	"encoding/json"
	"time"
)

// TaskBoxEvent 保存活动期次和收集代次，开盒后仍保留心愿的历史归属。
type TaskBoxEvent struct {
	ID          string          `gorm:"column:id;type:uuid;primaryKey;autoIncrement:false;comment:任务盒活动标识" json:"id"`
	Name        string          `gorm:"column:name;type:text;not null;comment:活动名称" json:"name"`
	Description string          `gorm:"column:description;type:text;not null;comment:活动说明" json:"description"`
	StartsAt    time.Time       `gorm:"column:starts_at;type:timestamptz;not null;comment:开始收集时刻" json:"starts_at"`
	OpensAt     time.Time       `gorm:"column:opens_at;type:timestamptz;not null;comment:统一开盒时刻" json:"opens_at"`
	Enabled     bool            `gorm:"column:enabled;not null;comment:活动入口是否开启" json:"enabled"`
	Version     int64           `gorm:"column:version;not null;comment:配置版本" json:"version"`
	Epoch       int64           `gorm:"column:epoch;not null;comment:收集代次" json:"epoch"`
	Category    string          `gorm:"column:category;type:text;not null;comment:当期临时心愿分类名称" json:"category"`
	Tag         string          `gorm:"column:tag;type:text;not null;comment:活动锁定标签" json:"tag"`
	Kinds       json.RawMessage `gorm:"column:kinds;type:jsonb;not null;comment:有序任务类别" json:"kinds"`
	Started     bool            `gorm:"column:started;not null;comment:期次已开始收集的持久标记" json:"started"`
	CreatedAt   time.Time       `gorm:"column:created_at;type:timestamptz;autoCreateTime:false;not null;comment:创建时刻" json:"created_at"`
	UpdatedAt   time.Time       `gorm:"column:updated_at;type:timestamptz;autoUpdateTime:false;not null;comment:最近修改时刻" json:"updated_at"`
}

// TableName 返回任务盒活动表。
func (TaskBoxEvent) TableName() string { return "public.task_box_events" }
