package entity

import (
	"encoding/json"
	"time"
)

// ShareConfigRelease 保留一次发布或回滚的不可变快照。
type ShareConfigRelease struct {
	Revision       int64           `gorm:"primaryKey;autoIncrement:false;comment:递增发布版号"`
	SchemaVersion  int             `gorm:"comment:客户端可识别的配置结构版本"`
	Config         json.RawMessage `gorm:"type:jsonb;comment:发布时的完整分享配置"`
	ImageAssetID   *string         `gorm:"->;-:migration;comment:从发布主图派生的素材版本"`
	PublishedAt    time.Time       `gorm:"comment:发布时间"`
	ActionID       string          `gorm:"comment:对应配置操作审计"`
	SourceRevision *int64          `gorm:"comment:回滚复制的来源版号"`
}

// TableName 返回分享配置发布表名。
func (ShareConfigRelease) TableName() string { return "public.share_config_releases" }
