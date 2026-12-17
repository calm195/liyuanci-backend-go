package app

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/privacy"
)

// recoverDeletion 按页重放、按任务处理。整轮只受进程取消约束，每个任务在领域内另有限时。
// 失败保留独立轮次，进程重启后从同一轮继续。数据库恢复到其他快照时不复用旧任务的核验进度。
func recoverDeletion(ctx context.Context, service *privacy.Service, db *gorm.DB, journal recoveryJournal, scope string, timeout time.Duration) error {
	var round string
	if scope == "account" {
		bounded, stop := context.WithTimeout(ctx, timeout)
		id, err := journal.AccountRecoveryRound(bounded, true)
		stop()
		if err != nil {
			return err
		}
		round = id
	}
	after := ""
	for {
		// 每个意图在 reconcileOne 中独立限时，前面的大批量任务不会消耗后续对象的预算。
		var next string
		var err error
		if scope == "account" {
			next, err = service.RecoverAccountRound(ctx, after, 100, round)
		} else {
			next, err = service.Recover(ctx, after, 100, scope)
		}
		if err != nil {
			return err
		}
		if next == "" {
			break
		}
		after = next
	}
	if err := drainDeletionTasks(ctx, service, db, scope, timeout); err != nil {
		return err
	}
	if err := verifyDeletionRecovery(ctx, db, journal, scope, round, timeout); err != nil {
		return err
	}
	if scope == "account" {
		bounded, stop := context.WithTimeout(ctx, timeout)
		defer stop()
		return journal.FinishAccountRecovery(bounded, round)
	}
	return nil
}

// drainDeletionTasks 只在显式恢复模式排空；延迟重试或未完成任务不能被当作恢复成功。
func drainDeletionTasks(ctx context.Context, service *privacy.Service, db *gorm.DB, scope string, timeout time.Duration) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		bounded, stop := context.WithTimeout(ctx, timeout)
		processed, err := service.ProcessNext(bounded, scope)
		stop()
		if err != nil {
			return err
		}
		if processed {
			continue
		}
		var count int64
		bounded, stop = context.WithTimeout(ctx, timeout)
		defer stop()
		if err := db.WithContext(bounded).Model(&entity.DeletionJob{}).
			Where("scope=? AND phase<>'completed'", scope).
			Count(&count).Error; err != nil || count != 0 {
			return command.ErrUnavailable
		}
		return nil
	}
}

// checkDeletionRecovery 在读取或外发开启前扫描包含已确认项的独立日志，任何恢复目标仍存在则拒绝启动。
// 由专用隐私进程先恢复屏障并完成重删；普通删除中断后的冷启动也采用同一失败关闭边界。
func checkDeletionRecovery(ctx context.Context, db *gorm.DB, journal recoveryJournal, scope string) error {
	if scope == "account" {
		id, e := journal.AccountRecoveryRound(ctx, false)
		if e != nil || id != "" {
			return command.ErrUnavailable
		}
	}
	return verifyDeletionRecovery(ctx, db, journal, scope, "", 30*time.Second)
}

func verifyDeletionRecovery(ctx context.Context, db *gorm.DB, journal recoveryJournal, scope, round string, timeout time.Duration) error {
	// 即使账本文件整体丢失，也不能把零条返回当作从未受理过线上清理。
	var expected, confirmed int64
	if scope == "account" {
		bounded, stop := context.WithTimeout(ctx, timeout)
		defer stop()
		if err := db.WithContext(bounded).Model(&entity.DeletionJob{}).Where("scope='account' AND online_cleanup").Count(&expected).Error; err != nil {
			return command.ErrUnavailable
		}
	}
	after := ""
	for {
		bounded, stop := context.WithTimeout(ctx, timeout)
		intents, e := journal.AllIntents(bounded, after, 100)
		stop()
		if e != nil {
			return e
		}
		for _, in := range intents {
			after = in.ID
			if in.Scope != scope {
				continue
			}
			if in.OnlineCleanup && scope == "account" {
				confirmed++
			}
			bounded, stop := context.WithTimeout(ctx, timeout)
			err := verifyDeletionIntent(bounded, db, journal, in, round)
			stop()
			if err != nil {
				return err
			}
		}
		if len(intents) < 100 {
			if expected != confirmed {
				return command.ErrUnavailable
			}
			return nil
		}
	}
}

func verifyDeletionIntent(ctx context.Context, db *gorm.DB, journal recoveryJournal, in privacy.Intent, round string) error {
	scope := in.Scope
	var n int64
	if scope == "evidence" {
		if e := db.WithContext(ctx).Model(&entity.EvidenceCase{}).Where("id=?", in.Target).Count(&n).Error; e != nil {
			return command.ErrUnavailable
		}
	} else if scope == "account" {
		var err error
		if in.OnlineCleanup {
			var job entity.DeletionJob
			err = db.WithContext(ctx).Where("job_id=? AND scope='account' AND online_cleanup AND phase='completed' AND objects_verified", in.ID).Take(&job).Error
			if err != nil || round != "" && (job.RecoveryRound == nil || *job.RecoveryRound != round) || privacy.CheckObjectRecovery(ctx, journal, in, job.ManifestHash) != nil {
				return command.ErrUnavailable
			}
		}
		n, err = privacy.AccountRemaining(ctx, db, in.Target)
		if err != nil {
			return command.ErrUnavailable
		}
	}
	if n != 0 {
		return command.ErrUnavailable
	}
	return nil
}
