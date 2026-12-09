package entity

import (
	"encoding/json"
	"time"
)

// Feedback 保存反馈密文及运营办结信息。
type Feedback struct {
	ID          string          `gorm:"column:id;type:uuid;primaryKey;autoIncrement:false;comment:随机反馈标识" json:"-"`
	AccountID   string          `gorm:"column:account_id;type:uuid;not null;comment:反馈提交账号" json:"-"`
	Version     int64           `gorm:"column:version;not null;default:1;comment:反馈并发控制版本" json:"-"`
	Status      string          `gorm:"column:status;not null;default:pending;comment:待处理或已办结状态" json:"-"`
	BodyCipher  json.RawMessage `gorm:"column:body_cipher;type:jsonb;not null;comment:按反馈标识绑定的正文密文" json:"-"`
	ReplyCipher json.RawMessage `gorm:"column:reply_cipher;type:jsonb;comment:按独立回复用途保护的密文" json:"-"`
	ResolvedBy  *string         `gorm:"column:resolved_by;type:uuid;comment:办结操作所属后台账号" json:"-"`
	ResolvedAt  *time.Time      `gorm:"column:resolved_at;type:timestamptz;comment:办结完成时间" json:"-"`
	CreatedAt   time.Time       `gorm:"column:created_at;type:timestamptz;not null;default:CURRENT_TIMESTAMP;autoCreateTime:false;autoUpdateTime:false;comment:首次提交时间" json:"-"`
}

// TableName 返回业务表的显式 schema 与表名。
func (Feedback) TableName() string { return "public.feedback" }
