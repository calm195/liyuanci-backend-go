package whisper

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/publishingpolicy"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// ImageMaxBytes 限制原始输入及去除元数据后的图片大小。
const ImageMaxBytes = 4 << 20

// ImageObjects 提供不可变的私有密文写入与完整性读取。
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

// UploadImage 先持久预约稳定密文，再在事务外扫描与写对象，最后复核作者资格完成上传。
// 响应丢失后相同键与相同规范化图片复用原资源，任何阶段失败均保留可清理引用。
func (s *Service) UploadImage(ctx context.Context, token, key, rid, media string, source io.Reader) (out Image, err error) {
	start := time.Now()
	defer s.completed("image_upload", rid, start, &err)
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
	data, validation, err := imageinput.Normalize(source, media, ImageMaxBytes, 16<<20)
	defer clear(data)
	if err != nil || validation.Width <= 20 || validation.Height <= 20 {
		return out, command.ErrInvalid
	}
	sum := sha256.Sum256(data)
	input := command.Input{Token: token, IdempotencyKey: key, RequestID: rid, Request: hex.EncodeToString(sum[:])}
	var row entity.WhisperImage
	definition := imageCommand("whisper.image.reserve")
	definition.PreserveStudentVerificationOnReplay = true
	definition.Apply = func(ctx context.Context, tx *command.Tx) (string, error) {
		if _, e := publishingpolicy.AdmitStudent(ctx, tx, publishingpolicy.Whisper); e != nil {
			return "", e
		}
		id := uuid.NewString()
		owner := tx.Actor().ID
		wrapped, e := s.codec.Encrypt(ctx, securedata.Binding{Purpose: "whisper_image", ObjectID: id, Version: 1}, data)
		if e != nil {
			return "", command.ErrUnavailable
		}
		cipher, e := json.Marshal(wrapped)
		if e != nil {
			return "", command.ErrInternal
		}
		row = entity.WhisperImage{ID: id, OwnerID: &owner, ObjectKey: "whisper-images/" + id, ByteSize: int64(len(data)), Width: validation.Width, Height: validation.Height, ScanState: "pending", UploadCipher: cipher, RemovableAfter: tx.Now().Add(24 * time.Hour)}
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
		if row.InstalledAt != nil {
			return nil
		}
		if row.UploadUntil != nil && row.UploadUntil.After(tx.Now()) {
			return command.ErrConflict
		}
		until := tx.Now().Add(90 * time.Second)
		changed := tx.DB().Model(&entity.WhisperImage{}).Where("id=? AND cleanup_started_at IS NULL", id).Update("upload_until", until)
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return command.ErrConflict
		}
		row.UploadUntil = &until
		return nil
	}
	if _, err = s.engine.Execute(ctx, definition, input); err != nil {
		return out, err
	}
	if row.InstalledAt != nil {
		return s.checkInstalledImage(ctx, actor, row.ID, row.ScanState, data)
	}
	defer func() {
		bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.config.Command.Timeout)
		defer cancel()
		_ = s.db.WithContext(bounded).Model(&entity.WhisperImage{}).Where("id=? AND upload_until=?", row.ID, *row.UploadUntil).Update("upload_until", nil).Error
	}()
	bounded, cancel := context.WithDeadline(ctx, *row.UploadUntil)
	defer cancel()
	approved, e := s.imageScanner.Scan(bounded, data, "image/png")
	if e != nil {
		return out, command.ErrUnavailable
	}
	if !approved {
		return out, s.rejectImage(bounded, row)
	}
	version, e := s.imageObjects.PutOnce(bounded, row.ObjectKey, row.UploadCipher)
	if e != nil || version == "" {
		return out, command.ErrUnavailable
	}
	state := "approved"
	if s.publicImage != nil {
		state = "pending"
	}
	install := imageCommand("whisper.image.install")
	install.Apply = func(ctx context.Context, tx *command.Tx) (string, error) {
		changed := tx.DB().WithContext(ctx).Model(&entity.WhisperImage{}).Where("id=? AND owner_id=? AND upload_until=? AND upload_until>? AND cleanup_started_at IS NULL AND removed_at IS NULL", row.ID, tx.Actor().ID, *row.UploadUntil, tx.Now()).Updates(map[string]any{"object_version": version, "scan_state": state, "upload_cipher": nil, "installed_at": tx.Now(), "upload_until": nil})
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
	return s.checkInstalledImage(bounded, actor, row.ID, out.ScanState, data)
}

func (s *Service) checkInstalledImage(ctx context.Context, actor, id, state string, data []byte) (Image, error) {
	if state != "pending" || s.publicImage == nil {
		return ownerImage(id, 0, state), nil
	}
	err := s.publicImage(ctx, actor, id, 3, data)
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
		Updates(map[string]any{"scan_state": "rejected", "upload_cipher": nil, "removable_after": time.Now().UTC()}).Error; err != nil {
		return err
	}
	return command.ErrContentViolation
}
