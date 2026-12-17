package privacy

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// 认领时在单条语句内递增代次，写回须同时匹配租约、代次和封存的清单。
func (s *Service) claimObject(ctx context.Context, job entity.DeletionJob) (entity.DeletionObjectItem, bool, error) {
	var rows []entity.DeletionObjectItem
	err := s.db.WithContext(ctx).Raw(`WITH candidate AS (
        SELECT i.job_id,i.item_hash FROM public.deletion_object_items i
        JOIN public.deletion_jobs j ON j.job_id=i.job_id
        WHERE j.job_id=? AND j.phase='verifying' AND j.manifest_hash=?
        AND i.verified_at IS NULL AND i.available_at<=clock_timestamp()
        AND (i.lease_until IS NULL OR i.lease_until<=clock_timestamp())
        ORDER BY i.lease_version,i.available_at,i.item_hash LIMIT 1 FOR UPDATE OF i SKIP LOCKED
    ) UPDATE public.deletion_object_items i
      SET lease_version=i.lease_version+1,lease_until=clock_timestamp()+(? * interval '1 millisecond')
      FROM candidate c WHERE i.job_id=c.job_id AND i.item_hash=c.item_hash
      RETURNING i.*`, job.JobID, job.ManifestHash, s.cfg.Command.Timeout.Milliseconds()).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return entity.DeletionObjectItem{}, false, err
	}
	return rows[0], true, nil
}

// 清单由隐私域认证。调用存储前复查原资产行已移除，恢复出的其他主体不能因键冲突被误删。
func (s *Service) eraseObject(ctx context.Context, job entity.DeletionJob, item entity.DeletionObjectItem, objects objectManifest) (err error) {
	token := hex.EncodeToString(item.ItemHash)
	o, ok := objects[token]
	if !ok || token != s.itemToken(job.JobID, o) || s.cfg.AccountObjects == nil || item.LeaseUntil == nil || !o.After.Equal(item.AvailableAt) {
		return command.ErrUnavailable
	}
	var model any
	switch o.Domain {
	case "staging":
		if o.Key != "media-staging/"+o.AssetID {
			return command.ErrUnavailable
		}
		model = &entity.StudentMediaReservation{}
	case "student_card":
		model = &entity.Asset{}
	case "avatar":
		model = &entity.AccountAvatar{}
	case "wish":
		model = &entity.WishImage{}
	case "whisper":
		model = &entity.WhisperImage{}
	default:
		return command.ErrUnavailable
	}
	var count int64
	if err = s.db.WithContext(ctx).Model(model).Where("id=?", o.AssetID).Count(&count).Error; err != nil || count != 0 {
		return command.ErrUnavailable
	}
	external, cancel := context.WithDeadline(ctx, *item.LeaseUntil)
	defer cancel()
	return s.cfg.AccountObjects.EraseAccountObject(external, o.Domain, o.Key, o.Version)
}

func (s *Service) recordObject(ctx context.Context, job entity.DeletionJob, item entity.DeletionObjectItem, success bool) error {
	changes := map[string]any{"lease_until": nil}
	if success {
		changes["verified_at"] = gorm.Expr("clock_timestamp()")
	}
	result := s.db.WithContext(ctx).Model(&entity.DeletionObjectItem{}).
		Where("job_id=? AND item_hash=? AND lease_version=? AND lease_until=? AND lease_until>clock_timestamp() AND verified_at IS NULL", job.JobID, item.ItemHash, item.LeaseVersion, item.LeaseUntil).
		Where("EXISTS (SELECT 1 FROM public.deletion_jobs WHERE job_id=? AND phase='verifying' AND manifest_hash=?)", job.JobID, job.ManifestHash).
		Updates(changes)
	if result.Error != nil || result.RowsAffected != 1 {
		return command.ErrUnavailable
	}
	return nil
}

// finishObjects 不持有业务锁调用对象存储。失败和到期未完成的预约保留明细，
// 当前批次完成也要逐项比对清单，避免缺失进度行造成假成功。
func (s *Service) finishObjects(ctx context.Context, job entity.DeletionJob) error {
	journal, ok := s.journal.(manifestJournal)
	if !ok || job.TargetRef == nil || job.Phase != "verifying" {
		return command.ErrUnavailable
	}
	in := Intent{ID: job.JobID, Target: *job.TargetRef, Scope: "account", OnlineCleanup: true}
	objects, hash, err := journal.manifest(ctx, in, nil)
	if err != nil || !bytes.Equal(hash, job.ManifestHash) {
		return command.ErrUnavailable
	}
	const batch = 16
	var processed int
	for range min(batch, len(objects)) {
		item, found, e := s.claimObject(ctx, job)
		if e != nil {
			return e
		}
		if !found {
			break
		}
		processed++
		e = s.eraseObject(ctx, job, item, objects)
		if err = s.recordObject(ctx, job, item, e == nil); err != nil {
			return err
		}
		if e != nil {
			return e
		}
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var current entity.DeletionJob
		if e := db.Where("job_id=?", job.JobID).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&current).Error; e != nil {
			return e
		}
		if current.Phase == "completed" {
			return nil
		}
		if current.Phase != "verifying" || !bytes.Equal(hash, current.ManifestHash) {
			return command.ErrUnavailable
		}
		var rows []entity.DeletionObjectItem
		if e := db.Where("job_id=?", job.JobID).Find(&rows).Error; e != nil {
			return e
		}
		if len(rows) != len(objects) {
			return command.ErrUnavailable
		}
		wait := false
		for _, item := range rows {
			token := hex.EncodeToString(item.ItemHash)
			o, found := objects[token]
			if !found || token != s.itemToken(job.JobID, o) || !o.After.Equal(item.AvailableAt) {
				return command.ErrUnavailable
			}
			if item.VerifiedAt == nil {
				wait = true
			}
		}
		if wait {
			if processed == batch {
				// 满批时保持任务可领取，隔离恢复过程可以连续排空同一任务。
				return nil
			}
			return errObjectsPending
		}
		remaining, e := AccountRemaining(ctx, db, in.Target)
		if e != nil || remaining != 0 {
			return command.ErrUnavailable
		}
		// 先确认恢复账本，后提交业务完成。中间崩溃时明细仍在，下次再核实同一清单。
		if e = s.journal.Confirm(ctx, job.JobID); e != nil {
			return errConfirmObjects
		}
		return db.Model(&current).Updates(map[string]any{
			"objects_verified": true, "phase": "completed", "target_ref": nil, "error_code": nil,
		}).Error
	})
}

var errObjectsPending = errors.New("注销对象仍在等待原预约或下一批清理")
var errConfirmObjects = errors.New("注销清单账本确认失败")

func (s *Service) advanceObjects(ctx context.Context, job entity.DeletionJob) error {
	err := s.finishObjects(ctx, job)
	if err == nil {
		return nil
	}
	if errors.Is(err, errObjectsPending) {
		return s.db.WithContext(ctx).Model(&entity.DeletionJob{}).Where("job_id=? AND phase='verifying'", job.JobID).
			Update("next_at", gorm.Expr("clock_timestamp()+(? * interval '1 millisecond')", s.cfg.RetryDelay.Milliseconds())).Error
	}
	code := "external_cleanup_unavailable"
	if errors.Is(err, errConfirmObjects) {
		code = "journal_confirmation_unavailable"
	}
	return s.deferJob(ctx, job.JobID, code)
}

// 持续失败只记录受控分类和队列汇总，任何账号、对象键或回执都不能进入日志。
func (s *Service) warnDelayedCleanup(ctx context.Context, code string, attempts int) {
	fields := []zap.Field{zap.String("category", code), zap.Int("attempts", attempts)}
	var summary struct {
		Pending int64
		Oldest  *time.Time
	}
	err := s.db.WithContext(ctx).Model(&entity.DeletionJob{}).
		Select("count(*) AS pending,min(created_at) AS oldest").
		Where("online_cleanup AND phase<>'completed'").Scan(&summary).Error
	if err == nil && summary.Oldest != nil {
		fields = append(fields, zap.Int64("pending", summary.Pending), zap.Duration("oldest_age", time.Since(*summary.Oldest)))
	}
	s.logger.Warn("注销清理持续失败，保留任务重试", fields...)
}
