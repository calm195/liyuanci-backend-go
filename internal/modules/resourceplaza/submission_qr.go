package resourceplaza

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strconv"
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
	var row entity.ResourceSubmissionQR
	err = s.db.WithContext(ctx).Select("png").Where("id=? AND version=?", submissionQRID, version).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, command.ErrNotFound
	}
	return row.PNG, normalizeError(err)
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
	png, _, err := imageinput.Normalize(src, mediaType, SubmissionQRMaxBytes, 4_000_000)
	defer clear(png)
	if errors.Is(err, imageinput.ErrImageInputTooLarge) || errors.Is(err, imageinput.ErrImageNormalizedTooLarge) {
		return out, ErrSubmissionQRTooLarge
	}
	if err != nil {
		return out, command.ErrInvalid
	}
	digest := sha256.Sum256(fmt.Appendf(nil, "%d:%x", expected, sha256.Sum256(png)))
	err = s.transaction(ctx, token, true, true, func(db *gorm.DB, a actor) error {
		_, e := s.resourceCommand(db, a, key, "PUT /admin/resource-submission-qr", digest[:], func() (string, error) {
			record := entity.ResourceSubmissionQR{ID: submissionQRID, Version: expected + 1, PNG: png}
			var write *gorm.DB
			if expected == 0 {
				write = db.Clauses(clause.OnConflict{DoNothing: true}).Create(&record)
			} else {
				write = db.Model(&record).Where("version=?", expected).Select("png", "version").Updates(&record)
			}
			if write.Error != nil {
				return "", write.Error
			}
			if write.RowsAffected != 1 {
				return "", command.ErrVersionConflict
			}
			return submissionQRID, s.audit(db, a, "submission_qr.replace", submissionQRID, record.Version, "")
		})
		if e == nil {
			out, e = submissionQRInfo(db)
		}
		return e
	})
	return out, err
}
