package app

import (
	"context"
	"time"

	"go.uber.org/zap"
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
func observeRecovery(ctx context.Context, db *gorm.DB, journal recoveryJournal, scope string, log *zap.Logger) error {
	start := time.Now()
	err := checkDeletionRecovery(ctx, db, journal, scope)
	log.Info("删除恢复门禁检查完成", zap.String("event", "recovery_gate"), zap.Duration("duration", time.Since(start)), zap.String("scope", scope), zap.Bool("failed", err != nil))
	return err
}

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
	return scanDeletionJournal(ctx, db, journal, scope, timeout, func(ctx context.Context, in privacy.Intent, job entity.DeletionJob) error {
		return verifyDeletionIntent(ctx, db, journal, in, job, round)
	})
}

// deletionJobsForIntents 不按范围过滤查询，否则范围错误的同号任务会被误认为尚未重建。
func deletionJobsForIntents(ctx context.Context, db *gorm.DB, ids []string) (map[string]entity.DeletionJob, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []entity.DeletionJob
	if err := db.WithContext(ctx).
		Select("job_id", "scope", "target_ref", "online_cleanup", "phase", "objects_verified", "recovery_round", "manifest_hash").
		Where("job_id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, command.ErrUnavailable
	}
	jobs := make(map[string]entity.DeletionJob, len(rows))
	for _, job := range rows {
		jobs[job.JobID] = job
	}
	return jobs, nil
}

// scanDeletionJournal 按独立账本分页，逐项核对数据库任务。清理进程启动时只核对依据，
// 允许账本领先业务快照，由恢复流程重建任务。放行读取与外发前还要逐项核验清理结果。
func scanDeletionJournal(
	ctx context.Context, db *gorm.DB, journal recoveryJournal, scope string, timeout time.Duration,
	verify func(context.Context, privacy.Intent, entity.DeletionJob) error,
) error {
	file, ok := journal.(*privacy.FileJournal)
	if !ok || !file.SnapshotsEnabled() {
		return scanDeletionPages(ctx, db, journal.AllIntents, scope, timeout, verify)
	}
	// 仅完整核验复用快照。旧轮次的核验结果不能跨越清单或意图变更。
	for range 2 {
		// 拿锁和最终复核各用一份预算，独立恢复命令的父上下文可能没有截止时间。
		bounded, stop := context.WithTimeout(ctx, timeout)
		snap, err := file.Snapshot(bounded)
		stop()
		if err != nil {
			return err
		}
		scanErr := scanDeletionPages(ctx, db, snap.AllIntents, scope, timeout, verify)
		bounded, stop = context.WithTimeout(ctx, timeout)
		current, err := snap.Finish(bounded)
		stop()
		if err != nil {
			return err
		}
		if current {
			return scanErr
		}
	}
	return command.ErrUnavailable
}

func scanDeletionPages(ctx context.Context, db *gorm.DB, read func(context.Context, string, int) ([]privacy.Intent, error), scope string, timeout time.Duration, verify func(context.Context, privacy.Intent, entity.DeletionJob) error) error {
	const pageSize = 100
	var matched int64
	after := ""
	for {
		bounded, stop := context.WithTimeout(ctx, timeout)
		intents, e := read(bounded, after, pageSize)
		stop()
		if e != nil {
			return e
		}
		ids := make([]string, 0, len(intents))
		for _, in := range intents {
			if in.ID <= after {
				return command.ErrUnavailable
			}
			after = in.ID
			if in.Scope == scope {
				ids = append(ids, in.ID)
			}
		}
		bounded, stop = context.WithTimeout(ctx, timeout)
		jobs, err := deletionJobsForIntents(bounded, db, ids)
		stop()
		if err != nil {
			return err
		}
		for _, in := range intents {
			if in.Scope != scope {
				continue
			}
			job, found := jobs[in.ID]
			if found {
				if job.Scope != scope || job.OnlineCleanup != in.OnlineCleanup ||
					(job.TargetRef != nil && *job.TargetRef != in.Target) {
					return command.ErrUnavailable
				}
				matched++
			}
			if verify != nil {
				bounded, stop := context.WithTimeout(ctx, timeout)
				err := verify(bounded, in, job)
				stop()
				if err != nil {
					return err
				}
			}
		}
		if len(intents) < pageSize {
			break
		}
	}
	// 只统计已按唯一 ID 匹配的行，额外的账本意图不能抵消遗失的旧版账号或证据任务。
	var expected int64
	bounded, stop := context.WithTimeout(ctx, timeout)
	defer stop()
	if err := db.WithContext(bounded).Model(&entity.DeletionJob{}).Where("scope=?", scope).Count(&expected).Error; err != nil || expected != matched {
		return command.ErrUnavailable
	}
	return nil
}

func verifyDeletionIntent(ctx context.Context, db *gorm.DB, journal recoveryJournal, in privacy.Intent, job entity.DeletionJob, round string) error {
	scope := in.Scope
	var n int64
	if scope == "evidence" {
		if e := db.WithContext(ctx).Model(&entity.EvidenceCase{}).Where("id=?", in.Target).Count(&n).Error; e != nil {
			return command.ErrUnavailable
		}
	} else if scope == "account" {
		var err error
		if in.OnlineCleanup {
			if job.Phase != "completed" || !job.ObjectsVerified ||
				(round != "" && (job.RecoveryRound == nil || *job.RecoveryRound != round)) ||
				privacy.CheckObjectRecovery(ctx, journal, in, job.ManifestHash) != nil {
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
