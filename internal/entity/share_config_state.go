package entity

import (
	"encoding/json"
	"time"
)

// ShareConfigState 保留唯一分享草稿和当前线上快照的指针。
type ShareConfigState struct {
	ID           string          `gorm:"comment:固定配置标识"`
	Draft        json.RawMessage `gorm:"type:jsonb;comment:尚未发布的完整配置"`
	DraftVersion int64           `gorm:"comment:草稿并发版本"`
	ImageAssetID *string         `gorm:"->;-:migration;comment:从草稿主图派生的素材版本"`
	BaseRevision *int64          `gorm:"comment:编辑时的线上版号，空值表示内置版"`
	LiveRevision *int64          `gorm:"comment:当前线上版号，空值表示内置版"`
	UpdatedAt    time.Time       `gorm:"autoUpdateTime:false;comment:最近提交时间"`
}

// TableName 返回分享配置状态表名。
func (ShareConfigState) TableName() string { return "public.share_config_state" }
