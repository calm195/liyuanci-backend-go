package chat

import (
	"context"
	"errors"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/execution/durable"
)

// 开盒提醒只针对当前有效的已审根楼，撤回占位不发提醒。
const taskBoxNoticeTargets = contentquery.TaskBoxRootScope + " AND e.status='approved'"

// TaskBoxNoticeWorker 使用任务自身的公开时间和投递标记作为持久队列。
type TaskBoxNoticeWorker struct {
	Paused bool
	DB     *gorm.DB
}

// ProcessNext 多进程跳过已锁任务，通知和投递标记原子提交。索引以接收人和根任务去重。
func (w TaskBoxNoticeWorker) ProcessNext(ctx context.Context) (durable.Consumption, error) {
	if w.Paused {
		return durable.Consumption{Deferred: true}, nil
	}
	result := w.DB.WithContext(ctx).Exec(`WITH due AS (
 SELECT e.id,w.owner_id ` + taskBoxNoticeTargets + `
 AND e.notified_at IS NULL ORDER BY e.visible_from,e.id LIMIT 64 FOR UPDATE OF e SKIP LOCKED
), marked AS (
 UPDATE public.task_box_entries e SET notified_at=statement_timestamp()
 FROM due WHERE due.id=e.id AND e.notified_at IS NULL
 RETURNING e.id,due.owner_id
)
 INSERT INTO public.notifications(id,recipient_id,type,target_ref)
 SELECT gen_random_uuid(),owner_id,'task_box_opened',id FROM marked
 ON CONFLICT(recipient_id,target_ref) WHERE type='task_box_opened' DO NOTHING`)
	if result.Error != nil {
		return durable.Consumption{}, result.Error
	}
	return durable.Consumption{Applied: result.RowsAffected > 0, Missing: result.RowsAffected == 0}, nil
}

// taskBoxNoticeScope 在分页前排除旧包不能处理的心愿、评论与开盒提醒。
func taskBoxNoticeScope(db *gorm.DB) *gorm.DB {
	if !command.TaskBoxSupported(db.Statement.Context) {
		return db.Where("type<>'task_box_opened'").
			Where("type NOT IN ('wish_published','wish_rejected','wish_comment') OR NOT EXISTS(SELECT 1 FROM public.wishes w WHERE w.id=notifications.target_ref AND w.task_box_event_id IS NOT NULL)").
			Where("type<>'wish_comment_rejected' OR NOT EXISTS(SELECT 1 FROM public.wish_comments c JOIN public.wishes w ON w.id=c.wish_id WHERE c.id=notifications.target_ref AND w.task_box_event_id IS NOT NULL)")
	}
	return db.Where("type<>'task_box_opened' OR EXISTS(SELECT 1 " + taskBoxNoticeTargets + " AND e.id=notifications.target_ref AND w.owner_id=notifications.recipient_id)")
}

func projectTaskBoxNotice(ctx context.Context, db *gorm.DB, row entity.Notification, out *Notification) error {
	if !command.TaskBoxSupported(ctx) {
		return nil
	}
	var ref string
	err := db.WithContext(ctx).Raw("SELECT w.id "+taskBoxNoticeTargets+" AND e.id=? AND w.owner_id=?", row.TargetRef, row.RecipientID).Scan(&ref).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if ref != "" {
		kind := "wish"
		out.TargetKind, out.TargetRef, out.TaskBoxEntryID = &kind, &ref, &row.TargetRef
		out.Notice = "你的任务盒有新任务可以查看了。"
	}
	return nil
}
