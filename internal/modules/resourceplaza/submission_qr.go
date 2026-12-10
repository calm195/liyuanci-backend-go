package resourceplaza

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// SubmissionQRMaxBytes 限制上传原图及规范化后的公开 PNG。
const SubmissionQRMaxBytes = 2 << 20

// ErrSubmissionQRTooLarge 表示原始文件或公开 PNG 超过投稿二维码的字节预算。
var ErrSubmissionQRTooLarge = errors.New("投稿二维码超过图片大小限制")

const submissionQRID = "3d51c3ae-6d50-4650-bb60-3fc5a2763740"

func submissionQRObjectKey(version int64, digest string) string {
	return "submission-qr/" + strconv.FormatInt(version, 10) + "/" + digest
}

// SubmissionQR 返回当前版本与本站图片地址；首次上传前地址为空。
type SubmissionQR struct {
	Version  int64   `json:"version"`
	ImageURL *string `json:"image_url"`
}

func submissionQRInfo(db *gorm.DB) (SubmissionQR, error) {
	var version int64
	err := db.Model(&entity.ResourceSubmissionQR{}).Where("id=?", submissionQRID).Select("version").Scan(&version).Error
	if err != nil || version == 0 {
		return SubmissionQR{}, err
	}
	path := "/api/v1/resource-submission-qr/images/" + strconv.FormatInt(version, 10)
	return SubmissionQR{Version: version, ImageURL: &path}, nil
}

// ReadSubmissionQR 查询公开投稿入口；后台读取额外复核资料管理岗位。
func (s *Service) ReadSubmissionQR(ctx context.Context, token, rid string, admin bool) (out SubmissionQR, err error) {
	defer s.done("submission_qr_read", rid, time.Now(), &err)
	if !admin {
		out, err = submissionQRInfo(s.db.WithContext(ctx))
		return out, normalizeError(err)
	}
	err = s.transaction(ctx, token, true, false, func(db *gorm.DB, _ actor) error {
		var e error
		out, e = submissionQRInfo(db)
		return e
	})
	return out, err
}

// SubmissionQRImage 仅返回请求版本仍然有效的图片。
func (s *Service) SubmissionQRImage(ctx context.Context, version int64, rid string) (_ []byte, err error) {
	defer s.done("submission_qr_image", rid, time.Now(), &err)
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Command.Timeout)
	defer cancel()
	db := s.db.WithContext(ctx)
	var row entity.ResourceSubmissionQR
	err = db.Select("object_key", "object_version").Where("id=? AND version=?", submissionQRID, version).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, command.ErrNotFound
	}
	if err != nil {
		return nil, normalizeError(err)
	}
	digest := strings.TrimPrefix(row.ObjectVersion, "sha256:")
	if len(digest) != 64 || row.ObjectKey != submissionQRObjectKey(version, digest) {
		return nil, command.ErrUnavailable
	}
	png, err := imageinput.ReadStoredPNG(ctx, s.cfg.SubmissionQRObjects, row.ObjectKey, row.ObjectVersion, SubmissionQRMaxBytes)
	if err != nil {
		return nil, command.ErrUnavailable
	}
	// 远端读取期间可能已更换二维码，再复核原发布引用后才交付字节。
	var current int64
	err = db.Model(&entity.ResourceSubmissionQR{}).Where("id=? AND version=? AND object_key=? AND object_version=?", submissionQRID, version, row.ObjectKey, row.ObjectVersion).Count(&current).Error
	if err != nil || current != 1 {
		clear(png)
		if err != nil {
			return nil, normalizeError(err)
		}
		return nil, command.ErrNotFound
	}
	return png, nil
}

// ReplaceSubmissionQR 在解码前检查岗位，并在最终写入事务中再次验证权限。
func (s *Service) ReplaceSubmissionQR(ctx context.Context, token, key, rid string, expected int64, mediaType string, src io.Reader) (out SubmissionQR, err error) {
	defer s.done("submission_qr_replace", rid, time.Now(), &err)
	if !validApplicationKey(key) || expected < 0 || expected >= MaxInteger {
		return out, command.ErrInvalid
	}
	if _, err = s.ReadSubmissionQR(ctx, token, rid, true); err != nil {
		return out, err
	}
	png, _, err := imageinput.NormalizeUpload(src, mediaType, SubmissionQRMaxBytes, 4_000_000)
	defer clear(png)
	if errors.Is(err, imageinput.ErrImageInputTooLarge) || errors.Is(err, imageinput.ErrImageNormalizedTooLarge) {
		return out, ErrSubmissionQRTooLarge
	}
	if err != nil {
		return out, command.ErrInvalid
	}
	imageDigest := sha256.Sum256(png)
	digest := sha256.Sum256(fmt.Appendf(nil, "%d:%x", expected, imageDigest))
	err = s.transaction(ctx, token, true, true, func(db *gorm.DB, a actor) error {
		_, e := s.resourceCommand(db, a, key, "PUT /admin/resource-submission-qr", digest[:], func() (string, error) {
			if err := s.writeSubmissionQR(db, expected, png, hex.EncodeToString(imageDigest[:])); err != nil {
				return "", err
			}
			return submissionQRID, s.audit(db, a, "submission_qr.replace", submissionQRID, expected+1, "")
		})
		if e == nil {
			out, e = submissionQRInfo(db)
		}
		return e
	})
	return out, err
}

func (s *Service) writeSubmissionQR(db *gorm.DB, expected int64, png []byte, digest string) error {
	// 二维码尚未配置时也要串行化版本检查，避免并发首次上传产生无效对象。
	if err := db.Exec("SELECT pg_catalog.pg_advisory_xact_lock(624109180, 1)").Error; err != nil {
		return err
	}
	current, err := submissionQRInfo(db)
	if err != nil {
		return err
	}
	if current.Version != expected {
		return command.ErrVersionConflict
	}
	if s.cfg.SubmissionQRObjects == nil {
		return command.ErrUnavailable
	}
	record := entity.ResourceSubmissionQR{ID: submissionQRID, Version: expected + 1}
	record.ObjectKey = submissionQRObjectKey(record.Version, digest)
	record.ObjectVersion, err = s.cfg.SubmissionQRObjects.PutOnce(db.Statement.Context, record.ObjectKey, png)
	if err != nil || strings.TrimPrefix(record.ObjectVersion, "sha256:") != digest {
		return command.ErrUnavailable
	}
	var write *gorm.DB
	if expected == 0 {
		write = db.Clauses(clause.OnConflict{DoNothing: true}).Create(&record)
	} else {
		write = db.Model(&record).Where("version=?", expected).Select("png", "version", "object_key", "object_version").Updates(&record)
	}
	if write.Error != nil {
		return write.Error
	}
	if write.RowsAffected != 1 {
		return command.ErrVersionConflict
	}
	return nil
}
