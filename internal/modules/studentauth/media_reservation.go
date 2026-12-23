package studentauth

import (
	"context"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/publishingpolicy"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// ReserveMediaUpload 在签发学生直传策略前持久化原图的清理依据。确认上传后仍保留预约，
// 因为正式头像或配图与桶里的暂存原图是不同对象。
func (s *Service) ReserveMediaUpload(ctx context.Context, token, rid, purpose, key string, expires time.Time) (err error) {
	start := time.Now()
	defer func() {
		err = safe(err)
		s.complete("media.reserve", rid, start, err)
	}()
	if !imageinput.IsAccountObjectKey("staging", key) || expires.After(start.Add(5*time.Minute)) ||
		(purpose != "task_box_feedback" && purpose != "wish" && purpose != "whisper" && purpose != "avatar") {
		return command.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, s.config.Command.Timeout)
	defer cancel()
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if e := setTimeout(ctx, db, s.config.Command.LockTimeout); e != nil {
			return e
		}
		// 与注销同一账号锁，不能把签发与登记分到注销截点两侧。
		owner, now, e := authorizeStudent(ctx, db, token)
		if e != nil {
			return e
		}
		if !expires.After(now) {
			return command.ErrUnavailable
		}
		// 首次签发与延长原键的写入期限都需复核处罚。头像不受内容发布认证策略影响。
		muted, banned, e := command.StudentRestrictions(ctx, db, owner.ID, now)
		if e != nil {
			return e
		}
		if muted || banned {
			return command.ErrForbidden
		}
		if purpose != "avatar" {
			kind := publishingpolicy.Wish
			if purpose == "task_box_feedback" {
				kind = publishingpolicy.Comment
			}
			if purpose == "whisper" {
				kind = publishingpolicy.Whisper
			}
			if _, e = publishingpolicy.Admit(ctx, db, kind, owner.Verification); e != nil {
				return e
			}
		}
		row := entity.StudentMediaReservation{ID: strings.TrimPrefix(key, "media-staging/"), OwnerID: owner.ID, Purpose: purpose, UploadUntil: expires.UTC()}
		// 原键重新签发只延长写入窗口；禁止把相同临时键转移给其他学生或用途。
		result := db.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "id"}},
			DoUpdates: clause.Assignments(map[string]any{"upload_until": gorm.Expr("GREATEST(student_media_reservations.upload_until, EXCLUDED.upload_until)")}),
			Where:     clause.Where{Exprs: []clause.Expression{gorm.Expr("student_media_reservations.owner_id=EXCLUDED.owner_id AND student_media_reservations.purpose=EXCLUDED.purpose")}},
		}).Create(&row)
		if result.Error != nil || result.RowsAffected != 1 {
			return command.ErrUnavailable
		}
		return nil
	})
}
