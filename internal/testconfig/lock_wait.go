package testconfig

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

// WaitForBlockedReader 确认另一事务真的在等本事务的锁，避免仅依靠固定延迟推断时序。
func WaitForBlockedReader(tx *gorm.DB) error {
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		var waiting bool
		err := tx.Raw(`SELECT EXISTS(SELECT FROM pg_locks
			WHERE NOT granted AND pg_backend_pid() = ANY(pg_blocking_pids(pid)))`).Scan(&waiting).Error
		if err != nil || waiting {
			return err
		}
		time.Sleep(5 * time.Millisecond)
	}
	return errors.New("未观察到并发读取等待当前事务")
}
