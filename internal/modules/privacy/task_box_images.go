package privacy

import (
	"context"
	"time"

	"gorm.io/gorm"
)

// 新版反馈带有引用索引。旧版只保留密文，无法确认时保守保留同一任务版本的图片。
// 只回收从未被反馈引用的附件，治理、证据和注销另走各自的清理流程。
const unusedTaskBoxImage = `i.type='image' AND i.status='approved'
 AND i.created_at<=statement_timestamp()-interval '24 hours'
 AND NOT EXISTS (SELECT 1 FROM public.task_box_entries f
 WHERE f.type='feedback' AND f.parent_id=i.parent_id AND f.parent_version=i.parent_version
 AND (f.image_refs IS NULL OR f.image_refs @> jsonb_build_array(i.id)))`

func (s *Service) cleanTaskBoxImages(ctx context.Context) (err error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Command.Timeout)
	defer cancel()
	start := time.Now()
	count := int64(0)
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var ids []string
		if e := db.Raw(`SELECT i.id FROM public.task_box_entries i WHERE ` + unusedTaskBoxImage +
			` ORDER BY i.created_at,i.id LIMIT 32 FOR UPDATE OF i SKIP LOCKED`).Scan(&ids).Error; e != nil || len(ids) == 0 {
			return e
		}
		// 与绑定共用行锁，再取一份已提交快照，避免漏掉选取候选期间刚刚提交的反馈。
		result := db.Exec(`UPDATE public.task_box_entries i SET status='removed',version=version+1,payload=NULL
 WHERE i.id IN ? AND `+unusedTaskBoxImage, ids)
		count = result.RowsAffected
		return result.Error
	})
	if err != nil || count > 0 {
		s.done("task_box_image.cleanup", "", start, &err)
	}
	return err
}
