package moderation

import (
	"context"
	"errors"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// candidateCursor 只保存上次检查的技术主键。旧任务按页扫描，重启可从头重做。
type candidateCursor struct {
	mu   sync.Mutex
	last string
	next time.Time
}

// backfillCandidate 为升级前未完成的暖评人工审核补做独立署名检查。
// 由持有原稿读取权的工作进程执行。普通审核详情不能自行接触原身份密文。
func (w *WhisperWorker) backfillCandidate(ctx context.Context) error {
	cursor := &w.candidates
	if !cursor.mu.TryLock() {
		return nil
	}
	defer cursor.mu.Unlock()
	if time.Now().Before(cursor.next) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, w.cfg.Consumer.Timeout)
	defer cancel()
	var ids []string
	q := w.db.WithContext(ctx).Table("public.moderation_tasks AS t").
		Joins("JOIN public.whisper_comment_versions v ON v.review_task_id=t.id AND v.content_version=t.content_version").
		Joins("JOIN public.moderation_scans s ON s.task_id=t.id AND NOT s.crisis_hit").
		Where("t.status='human_required' AND v.identity_mode='semi' AND NOT v.comment_experience")
	if cursor.last != "" {
		q = q.Where("t.id>?", cursor.last)
	}
	if e := q.Order("t.id").Limit(1).Pluck("t.id", &ids).Error; e != nil {
		return e
	}
	if len(ids) == 0 {
		cursor.last = ""
		cursor.next = time.Now().Add(time.Minute)
		return nil
	}
	cursor.last = ids[0]
	return w.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var task entity.ModerationTask
		if e := db.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Where("id=? AND status='human_required'", ids[0]).Take(&task).Error; e != nil {
			if errors.Is(e, gorm.ErrRecordNotFound) {
				return nil
			}
			return e
		}
		r, e := loadWhisper(ctx, db, task.ID)
		if errors.Is(e, command.ErrNotFound) {
			return nil
		}
		if e != nil {
			return e
		}
		if r.registry.Kind != "whisper_comment" || r.IdentityMode != "semi" {
			return nil
		}
		ok, e := whisperEligible(ctx, db, r)
		if e != nil || !ok {
			return e
		}
		scan, e := ordinaryWhisper(db, r)
		if errors.Is(e, command.ErrNotFound) {
			return nil
		}
		if e != nil {
			return e
		}
		var a WhisperAssessment
		if e = decryptEvidence(ctx, w.codec, "whisper_moderation_projection", task.ID, scan.ProjectionCipher, &a); e != nil {
			return e
		}
		if a.NicknameProof != nil {
			return nil
		}
		_, snapshot, e := whisperDecrypt(ctx, db, w.codec, r)
		if e != nil {
			return e
		}
		if snapshot.Mode != "semi" {
			return command.ErrUnavailable
		}
		// 使用同轮词库、分析器已生成的候选，单独核对输入和替换结果，缺失时不凭空补写。
		a.NicknameProof, a.ProfileNickname, e = checkNickname(task, snapshot.ProfileNickname, a.ProfileNickname)
		if e != nil {
			return e
		}
		raw, _, e := encryptEvidence(ctx, w.codec, "whisper_moderation_projection", task.ID, a)
		if e != nil {
			return e
		}
		return db.Model(&entity.ModerationScan{}).Where("task_id=? AND projection_cipher=?::jsonb", task.ID, string(scan.ProjectionCipher)).Update("projection_cipher", raw).Error
	})
}
