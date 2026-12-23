package entity

import (
	"encoding/json"
	"time"
)

// TaskBoxEntry 保存任务盒封存投递、反馈、讨论及治理记录。
type TaskBoxEntry struct {
	ScreenAttempts       int             `gorm:"column:screen_attempts;not null;default:0;comment:当前版本载荷无效次数" json:"-"`
	ScreenNextAt         *time.Time      `gorm:"column:screen_next_at;comment:最早重试筛查时间" json:"-"`
	ScreenAttention      bool            `gorm:"column:screen_attention;not null;default:false;comment:筛查失败待人工修复" json:"-"`
	SealedPreviewVersion *int            `gorm:"column:sealed_preview_version;type:integer;comment:本人确认的封存卡面规则版本" json:"-"`
	ImageRefs            json.RawMessage `gorm:"column:image_refs;type:jsonb;comment:反馈引用的有序图片标识" json:"-"`
	Screening            string          `gorm:"column:screening;type:text;not null;default:queued;comment:任务盒词库筛查状态" json:"-"`
	NicknameVersion      *int64          `gorm:"column:nickname_version;type:bigint;comment:昵称绑定版本" json:"-"`
	ID                   string          `gorm:"column:id;primaryKey;autoIncrement:false;type:uuid;comment:内容标识" json:"-"`
	WishID               string          `gorm:"column:wish_id;type:uuid;comment:所属心愿" json:"-"`
	AuthorID             string          `gorm:"column:author_id;type:uuid;comment:作者" json:"-"`
	ParentID             *string         `gorm:"column:parent_id;type:uuid;comment:绑定任务或举报目标" json:"-"`
	ParentVersion        int64           `gorm:"column:parent_version;type:bigint;comment:目标正文版本" json:"-"`
	Type                 string          `gorm:"column:type;type:text;comment:内容类型" json:"-"`
	Kind                 string          `gorm:"column:kind;type:text;comment:任务类别或图片类型" json:"-"`
	Status               string          `gorm:"column:status;type:text;comment:审核状态" json:"-"`
	Version              int64           `gorm:"column:version;type:bigint;comment:操作版本" json:"-"`
	Revision             int64           `gorm:"column:revision;type:bigint;comment:正文版本" json:"-"`
	Payload              json.RawMessage `gorm:"column:payload;type:jsonb;comment:正文与图片密文" json:"-"`
	Receipt              *string         `gorm:"column:receipt;type:text;comment:投递或封键摘要" json:"-"`
	CreatedAt            time.Time       `gorm:"column:created_at;type:timestamptz;comment:受理时刻" json:"-"`
	VisibleFrom          *time.Time      `gorm:"column:visible_from;type:timestamptz;comment:最早公开时刻" json:"-"`
	NotifiedAt           *time.Time      `gorm:"column:notified_at;type:timestamptz;comment:开盒提醒登记时刻" json:"-"`
}

// TableName 返回显式业务表名。
func (TaskBoxEntry) TableName() string { return "public.task_box_entries" }

// TaskBoxLog 保存任务盒配置和审核审计。
type TaskBoxLog struct {
	ID        string          `gorm:"column:id;primaryKey;autoIncrement:false;type:uuid;comment:操作标识" json:"-"`
	EventID   string          `gorm:"column:event_id;type:uuid;comment:活动标识" json:"-"`
	EntryID   *string         `gorm:"column:entry_id;type:uuid;comment:审核对象" json:"-"`
	AdminID   string          `gorm:"column:admin_id;type:uuid;comment:操作员" json:"-"`
	Action    string          `gorm:"column:action;type:text;comment:操作类型" json:"-"`
	Version   int64           `gorm:"column:version;type:bigint;comment:结果版本" json:"-"`
	Snapshot  json.RawMessage `gorm:"column:snapshot;type:jsonb;comment:活动配置快照或加密的审核理由" json:"-"`
	CreatedAt time.Time       `gorm:"column:created_at;type:timestamptz;comment:操作时间" json:"-"`
}

// TableName 返回显式业务表名。
func (TaskBoxLog) TableName() string { return "public.task_box_logs" }
