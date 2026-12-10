package whisper

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/publishingpolicy"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// ImageMaxBytes 限制原始输入及去除元数据后的图片大小。
const ImageMaxBytes = 4 << 20

// ImageObjects 提供不可变的私有图片写入与完整性读取。
type ImageObjects interface {
	PutOnce(context.Context, string, []byte) (string, error)
	Open(context.Context, string, string) (io.ReadCloser, error)
}

// ImageScanner 对规范化图片执行安全审核，故障与拒绝分别处理。
type ImageScanner interface {
	Scan(context.Context, []byte, string) (bool, error)
}

// Image 表示受权限约束的图片引用。
type Image struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	Position  int16  `json:"position"`
	ScanState string `json:"scan_state"`
}

// SetImages 注入私有对象和媒体检测适配器。
func (s *Service) SetImages(objects ImageObjects, scanner ImageScanner, check command.PublicImageCheck) {
	s.imageObjects, s.imageScanner, s.publicImage = objects, scanner, check
}

// SetImageBudget 在应用监听前注入与心愿共享的图像处理预算。
func (s *Service) SetImageBudget(budget *imageinput.ContentImageBudget) {
	s.imageBudget = budget
}

// ImagesEnabled 表示上传所需的运行资源已经装配。
func (s *Service) ImagesEnabled() bool {
	return s.config.Enabled && s.imageObjects != nil && s.imageScanner != nil
}

func imageCommand(kind string) command.Definition {
	return command.Definition{Kind: kind, Method: "POST", ResourcePath: "/api/v1/me/whispers/images/" + kind, ActorKind: "student", Access: command.Ordinary, RetainReceipt: true,
		Discover: func(context.Context, *gorm.DB, command.Subject) (command.Discovery, error) {
			return command.Discovery{}, nil
		},
		Authorize: func(context.Context, *command.Tx) error { return nil },
	}
}

// UploadImage 先持久预约不可变对象键，再在事务外扫描和写入图片，最后复核作者资格完成上传。
// 响应丢失后相同键与相同规范化图片复用原资源，任何阶段失败均保留可清理引用。
func (s *Service) UploadImage(ctx context.Context, token, key, rid, media string, source io.Reader) (out Image, err error) {
	start := time.Now()
	var timings imageinput.ContentImageTimings
	defer s.completed("image_upload", rid, start, &err, &timings)
	if !ValidKey(key) {
		return out, command.ErrInvalid
	}
	if !s.ImagesEnabled() {
		return out, command.ErrUnavailable
	}
	var actor string
	err = s.transaction(ctx, func(db *gorm.DB, now time.Time) error {
		who, e := reader(ctx, db, token, now, false)
		if e != nil {
			return e
		}
		if who.Restricted {
			return command.ErrForbidden
		}
		actor = who.ID
		return nil
	})
	if err != nil {
		return out, err
	}
	select {
	case s.imageSlots <- struct{}{}:
		defer func() { <-s.imageSlots }()
	default:
		return out, command.ErrUnavailable
	}
	upload, err := s.imageBudget.Normalize(ctx, source, media, ImageMaxBytes, &timings)
	if err != nil {
		return out, err
	}
	defer upload.Clear()
	input := command.Input{Token: token, IdempotencyKey: key, RequestID: rid, Request: upload.Digest()}
	var row entity.WhisperImage
	definition := imageCommand("whisper.image.reserve")
	definition.PreserveStudentVerificationOnReplay = true
	definition.Apply = func(ctx context.Context, tx *command.Tx) (string, error) {
		if _, e := publishingpolicy.AdmitStudent(ctx, tx, publishingpolicy.Whisper); e != nil {
			return "", e
		}
		id := uuid.NewString()
		owner := tx.Actor().ID
		row = entity.WhisperImage{
			ID: id, OwnerID: &owner, ObjectKey: imageinput.ContentObjectKey("whisper", id),
			ByteSize: int64(len(upload.Data)), Width: upload.Width, Height: upload.Height,
			ScanState: "pending", RemovableAfter: tx.Now().Add(24 * time.Hour),
		}
		return id, tx.DB().WithContext(ctx).Create(&row).Error
	}
	definition.Resolve = func(ctx context.Context, tx *command.Tx, id string) error {
		if e := tx.DB().WithContext(ctx).Where("id=? AND owner_id=?", id, tx.Actor().ID).Take(&row).Error; e != nil {
			return command.ErrNotFound
		}
		if row.ScanState == "rejected" {
			return command.ErrContentViolation
		}
		if row.RemovedAt != nil || row.CleanupStartedAt != nil {
			return command.ErrConflict
		}
		// 切换前的预约和历史对象只由离线工具处理，在线写入仅接受新对象键。
		if row.ObjectKey != imageinput.ContentObjectKey("whisper", id) {
			return command.ErrConflict
		}
		if row.InstalledAt != nil {
			return nil
		}
		if row.UploadUntil != nil && row.UploadUntil.After(tx.Now()) {
			return command.ErrConflict
		}
		until := tx.Now().Add(90 * time.Second)
		changed := tx.DB().Model(&entity.WhisperImage{}).
			Where(
				"id=? AND object_key=? AND scan_state<>'rejected' AND installed_at IS NULL AND cleanup_started_at IS NULL AND removed_at IS NULL AND (upload_until IS NULL OR upload_until<=?)",
				id, row.ObjectKey, tx.Now(),
			).
			Update("upload_until", until)
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return command.ErrConflict
		}
		row.UploadUntil = &until
		return nil
	}
	if _, err = s.engine.Execute(ctx, definition, input); errors.Is(err, command.ErrIdempotencyConflict) {
		matched, e := s.imageBudget.LegacyPNG(ctx, &upload, ImageMaxBytes, &timings)
		if e != nil {
			return out, e
		}
		if matched {
			// 仅复用旧版回执。如果回执已过期，禁止用旧编码创建新预约。
			input.Request = upload.Digest()
			definition.Apply = func(context.Context, *command.Tx) (string, error) { return "", command.ErrIdempotencyConflict }
			_, err = s.engine.Execute(ctx, definition, input)
		}
	}
	upload.ForgetLegacy()
	if err != nil {
		return out, err
	}
	if row.InstalledAt != nil {
		return s.checkInstalledImage(ctx, actor, row.ID, row.ScanState, upload.Data, &timings)
	}
	defer func() {
		bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.config.Command.Timeout)
		defer cancel()
		_ = s.db.WithContext(bounded).Model(&entity.WhisperImage{}).Where("id=? AND upload_until=?", row.ID, *row.UploadUntil).Update("upload_until", nil).Error
	}()
	bounded, cancel := context.WithDeadline(ctx, *row.UploadUntil)
	defer cancel()
	stage := time.Now()
	approved, e := s.imageScanner.Scan(bounded, upload.Data, upload.Media)
	timings.Safety = time.Since(stage)
	if e != nil {
		return out, command.ErrUnavailable
	}
	if !approved {
		return out, s.rejectImage(bounded, row)
	}
	stored, e := s.imageBudget.StoreContentImage(bounded, s.imageObjects, row.ObjectKey, upload.Data, &timings)
	if e != nil {
		return out, command.ErrUnavailable
	}
	state := "approved"
	if s.publicImage != nil {
		state = "pending"
	}
	install := imageCommand("whisper.image.install")
	install.Apply = func(ctx context.Context, tx *command.Tx) (string, error) {
		changed := tx.DB().WithContext(ctx).Model(&entity.WhisperImage{}).
			Where(
				"id=? AND owner_id=? AND object_key=? AND upload_until=? AND upload_until>? AND cleanup_started_at IS NULL AND removed_at IS NULL",
				row.ID, tx.Actor().ID, row.ObjectKey, *row.UploadUntil, tx.Now(),
			).
			Updates(map[string]any{
				"object_version":    stored.Original,
				"thumbnail_version": stored.Thumbnail,
				"preview_version":   stored.Preview,
				"scan_state":        state,
				"installed_at":      tx.Now(),
				"upload_until":      nil,
			})
		if changed.Error != nil {
			return "", changed.Error
		}
		if changed.RowsAffected != 1 {
			return "", command.ErrConflict
		}
		return row.ID, nil
	}
	install.Resolve = func(ctx context.Context, tx *command.Tx, id string) error {
		var current entity.WhisperImage
		if e := tx.DB().WithContext(ctx).Where("id=? AND owner_id=? AND installed_at IS NOT NULL AND removed_at IS NULL AND cleanup_started_at IS NULL", id, tx.Actor().ID).Take(&current).Error; e != nil {
			return command.ErrNotFound
		}
		out = ownerImage(current.ID, 0, current.ScanState)
		return nil
	}
	_, err = s.engine.Execute(bounded, install, input)
	if err != nil {
		return Image{}, err
	}
	return s.checkInstalledImage(bounded, actor, row.ID, out.ScanState, upload.Data, &timings)
}

func (s *Service) checkInstalledImage(ctx context.Context, actor, id, state string, data []byte, timings *imageinput.ContentImageTimings) (Image, error) {
	if state != "pending" || s.publicImage == nil {
		return ownerImage(id, 0, state), nil
	}
	start := time.Now()
	err := s.publicImage(ctx, actor, id, 3, data)
	timings.WeChat = time.Since(start)
	switch {
	case err == nil || errors.Is(err, command.ErrContentReview):
		state = "approved"
	case errors.Is(err, command.ErrContentViolation):
		state = "rejected"
	case errors.Is(err, command.ErrMediaReviewPending):
		return ownerImage(id, 0, state), nil
	default:
		return Image{}, err
	}
	if err := RecordImageReview(ctx, s.db, actor, id, state); err != nil {
		return Image{}, err
	}
	return ownerImage(id, 0, state), nil
}

// RecordImageReview 保存不可变图片的首个供应商终态，已撤权图片不会被恢复。
func RecordImageReview(ctx context.Context, db *gorm.DB, actor, id, state string) error {
	if !ValidID(actor) || !ValidID(id) || state != "approved" && state != "rejected" {
		return command.ErrInvalid
	}
	return db.WithContext(ctx).Model(&entity.WhisperImage{}).
		Where("id=? AND owner_id=? AND installed_at>statement_timestamp()-interval '35 minutes' AND scan_state='pending' AND cleanup_started_at IS NULL AND removed_at IS NULL AND EXISTS (SELECT 1 FROM public.accounts a WHERE a.id=owner_id AND a.lifecycle='active')", id, actor).
		Update("scan_state", state).Error
}

func (s *Service) rejectImage(ctx context.Context, row entity.WhisperImage) error {
	if err := s.db.WithContext(ctx).Model(&entity.WhisperImage{}).
		Where("id=? AND upload_until=?", row.ID, *row.UploadUntil).
		Updates(map[string]any{"scan_state": "rejected", "removable_after": time.Now().UTC()}).Error; err != nil {
		return err
	}
	return command.ErrContentViolation
}
