package entity

import (
	"encoding/json"
	"time"
)

// CareResourceVersion 同一行保存发布快照、操作者及命令回执。
type CareResourceVersion struct {
	Version     int64           `gorm:"column:version;primaryKey;autoIncrement:false;comment:生效版本"`
	Resource    json.RawMessage `gorm:"column:resource;type:jsonb;not null;comment:渠道资料"`
	ActorID     string          `gorm:"column:actor_id;type:uuid;not null;comment:发布管理员"`
	KeyHash     []byte          `gorm:"column:key_hash;not null;comment:幂等键摘要"`
	BodyHash    []byte          `gorm:"column:body_hash;not null;comment:请求摘要"`
	PublishedAt time.Time       `gorm:"column:published_at;not null;default:CURRENT_TIMESTAMP;comment:发布时间"`
}

// TableName 返回配置版本表。
func (CareResourceVersion) TableName() string { return "public.care_resource_versions" }
