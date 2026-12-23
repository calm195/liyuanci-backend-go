package wish

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// approveBoxEntry 机审和人工决定共用楼层、账号和最早公开时刻校验。
func approveBoxEntry(ctx context.Context, db *gorm.DB, row *boxRow, owner string, opensAt, now time.Time) error {
	if err := boxCheckTarget(ctx, db, *row, "", owner, now); err != nil {
		return err
	}
	row.Status = "approved"
	if now.Before(opensAt) {
		now = opensAt
	}
	row.VisibleFrom = &now
	return nil
}

// AutoApproveBoxEntry 在筛查事务持有当前稿行锁并写入 clear 后调用。
// 资格变化时保留待审，数据库异常则回滚整个筛查，避免发布失效版本。
func AutoApproveBoxEntry(ctx context.Context, db *gorm.DB, row entity.TaskBoxEntry) error {
	switch row.Type {
	case "task", "reply", "feedback":
	default:
		return command.ErrInvalid
	}
	if command.TaskBoxWritesPaused(ctx, row.Type) {
		return nil
	}
	a, err := readAggregate(ctx, db, row.WishID, false)
	if errors.Is(err, command.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var now time.Time
	if err := db.Raw("SELECT clock_timestamp()").Scan(&now).Error; err != nil {
		return err
	}
	if a.event == nil || a.row.OperationalHidden || checkPublicState(now, a.owner, a.snapshot) != nil {
		return nil
	}
	if err := approveBoxEntry(ctx, db, &row, a.row.OwnerID, a.event.OpensAt, now); err != nil {
		if errors.Is(err, command.ErrNotFound) || errors.Is(err, command.ErrConflict) {
			return nil
		}
		return err
	}
	// 将最终资格判断放在写入语句中。父楼改稿、撤回或署名失效时不更新该行。
	eligible := boxReviewScope(db, now).Select("id").
		Where("id=? AND status='pending' AND version=? AND revision=?", row.ID, row.Version, row.Revision)
	return db.Model(&row).Where("id IN (?)", eligible).
		Updates(boxMap{
			"status":       row.Status,
			"visible_from": row.VisibleFrom,
			"version":      row.Version + 1,
		}).Error
}
