package entity

import (
	"encoding/json"
	"time"
)

// CommunityGuideAction 保存攻略运营命令的审计事实。
type CommunityGuideAction struct {
	ID         string          `gorm:"comment:审计记录标识"`
	OperatorID string          `gorm:"comment:运营操作者"`
	TargetID   string          `gorm:"comment:目标攻略、评论或配置标识"`
	Operation  string          `gorm:"comment:操作种类"`
	Before     json.RawMessage `gorm:"comment:修改前状态投影"`
	After      json.RawMessage `gorm:"comment:修改后状态投影"`
	Reason     string          `gorm:"comment:治理或驳回理由"`
	ChangedAt  time.Time       `gorm:"comment:运营操作提交时间"`
}

// TableName 返回攻略运营审计表名。
func (CommunityGuideAction) TableName() string { return "public.community_guide_actions" }
