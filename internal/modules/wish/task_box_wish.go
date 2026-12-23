package wish

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

const taskBoxCategory = "task_box"

// WithTaskBoxCapability 声明客户端可处理任务盒永久心愿和独立投递流程。
func WithTaskBoxCapability(ctx context.Context, enabled bool) context.Context {
	return command.WithTaskBoxCapability(ctx, enabled)
}

// TaskBoxSupported 复核读取开关及客户端协议。所有动作仍须核对账号、期次和心愿状态。
func TaskBoxSupported(ctx context.Context) bool {
	return command.TaskBoxSupported(ctx)
}

// TaskBoxReadV2 只控制新版读取投影，写入另验逐次确认。
func TaskBoxReadV2(ctx context.Context) bool {
	return command.TaskBoxReadV2(ctx)
}

// TaskBoxPhase 使用数据库时间。收集期间暂停不改变原开盒时间。
func TaskBoxPhase(event entity.TaskBoxEvent, now time.Time) string {
	if !now.Before(event.OpensAt) && (event.Enabled || event.Started) {
		if event.Enabled {
			return "open"
		}
		return "closed"
	}
	if !event.Enabled {
		if event.Started {
			return "paused"
		}
		return "draft"
	}
	if now.Before(event.StartsAt) {
		return "scheduled"
	}
	return "collecting"
}

// TaskBoxFields 只在支持任务盒的请求中投影所属期次和固定标签。
type TaskBoxFields struct {
	TaskBoxEventID      string     `json:"task_box_event_id,omitempty"`
	TaskBoxEventName    string     `json:"task_box_event_name,omitempty"`
	TaskBoxEventVersion int64      `json:"task_box_event_version,omitempty"`
	TaskBoxCategory     string     `json:"task_box_category,omitempty"`
	TaskBoxTag          string     `json:"task_box_tag,omitempty"`
	TaskBoxOpensAt      *time.Time `json:"task_box_opens_at,omitempty"`
	TaskBoxPhase        string     `json:"task_box_phase,omitempty"`
}

func taskBoxFields(event *entity.TaskBoxEvent, now time.Time) TaskBoxFields {
	if event == nil {
		return TaskBoxFields{}
	}
	return TaskBoxFields{
		TaskBoxEventID: event.ID, TaskBoxEventName: event.Name, TaskBoxCategory: event.Category,
		TaskBoxEventVersion: event.Version, TaskBoxTag: event.Tag,
		TaskBoxOpensAt: &event.OpensAt, TaskBoxPhase: TaskBoxPhase(*event, now),
	}
}

// lockTaskBoxEvent 与活动关闭串行。等待锁期间可能已到开盒时刻，必须在取锁后重读时钟。
func lockTaskBoxEvent(ctx context.Context, db *gorm.DB, id string) (event entity.TaskBoxEvent, now time.Time, err error) {
	if !validWishID(id) {
		return event, now, command.ErrInvalid
	}
	db = db.WithContext(ctx)
	err = db.Clauses(clause.Locking{Strength: "SHARE"}).Where("id=?", id).Take(&event).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = command.ErrNotFound
	}
	if err == nil {
		err = db.Raw("SELECT clock_timestamp()").Scan(&now).Error
	}
	return
}

func checkTaskBoxCollection(ctx context.Context, db *gorm.DB, id string, input *ContentInput, editing bool) (entity.TaskBoxEvent, error) {
	event, now, err := lockTaskBoxEvent(ctx, db, id)
	if err != nil {
		return event, err
	}
	if TaskBoxPhase(event, now) != "collecting" {
		return event, command.ErrConflict
	}
	if input != nil {
		if input.Category != taskBoxCategory || input.TaskBoxEventID != id {
			return event, command.ErrInvalid
		}
		if input.ExpectedTaskBoxEventVersion != event.Version {
			return event, command.ErrVersionConflict
		}
		// 改稿省略话题时由 TopicsForWrite 继承上一稿的额外话题及锁定标签。
		if editing && input.Topics == nil && input.TitleTopics == nil {
			return event, nil
		}
		// 由服务端注入当期规范拼写，后续话题标准化会合并手填的同名项。
		tag := event.Tag
		if !strings.HasPrefix(tag, "#") && !strings.HasPrefix(tag, "＃") {
			tag = "#" + tag
		}
		input.Topics = append([]string{tag}, input.Topics...)
	}
	return event, nil
}

func taskBoxActionAllowed(a aggregate, now time.Time, action Action) bool {
	if a.event == nil || action == Withdraw || action == DeleteDraft {
		return true
	}
	return a.row.PublishedAt == nil && a.row.FirstPublishedAt == nil && TaskBoxPhase(*a.event, now) == "collecting"
}

func taskBoxDiscussionAllowed(ctx context.Context, db *gorm.DB, w entity.Wish) error {
	if w.TaskBoxEventID == nil {
		return nil
	}
	if command.TaskBoxWritesPaused(ctx, "comment") {
		return command.ErrUnavailable
	}
	if !TaskBoxSupported(ctx) {
		return command.ErrClientUpgradeRequired
	}
	var open bool
	if err := db.WithContext(ctx).Raw("SELECT EXISTS(SELECT 1 FROM public.task_box_events WHERE id=? AND opens_at<=clock_timestamp())", *w.TaskBoxEventID).Scan(&open).Error; err != nil {
		return err
	}
	if !open {
		return command.ErrConflict
	}
	return nil
}

// ownsBoxSlot 仅在账号锁内核实占位。未公开稿撤回后可在没有新盒时重新申请。
// 实际申请与释放由心愿写入触发器在同一事务完成，批量治理也走同一条路径。
func ownsBoxSlot(db *gorm.DB, eventID, ownerID, wishID string, allowFree bool) (bool, error) {
	var slot entity.TaskBoxOwnerSlot
	result := db.Where("event_id=? AND owner_id=?", eventID, ownerID).Limit(1).Find(&slot)
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected == 0 {
		return allowFree, nil
	}
	return wishID != "" && slot.WishID == wishID, nil
}

func requireBoxSlot(ctx context.Context, db *gorm.DB, eventID, ownerID, wishID string, allowFree bool) error {
	if command.TaskBoxWritesPaused(ctx, "owner") {
		return command.ErrUnavailable
	}
	ok, err := ownsBoxSlot(db, eventID, ownerID, wishID, allowFree)
	if err != nil {
		return err
	}
	if !ok {
		return command.ErrTaskBoxAlreadyCreated
	}
	return nil
}
