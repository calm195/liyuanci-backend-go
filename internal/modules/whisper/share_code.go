package whisper

import (
	"context"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

type ShareCodes interface {
	MiniappCode(context.Context, string, string, string) ([]byte, error)
}

type ShareCode struct {
	Revision       int64  `json:"revision"`
	Image          []byte `json:"image_base64"`
	ContentVersion int64  `json:"content_version"`
}

// SetShareCodes 在服务监听前装配现有微信小程序码供应商。
func (s *Service) SetShareCodes(codes ShareCodes) {
	s.shareCodes = codes
}

// ShareCode 只为当前可读版本生成小程序码，扫码时仍由公开详情复核帖子的当前状态。
func (s *Service) ShareCode(ctx context.Context, token, rid, id, env string) (out ShareCode, err error) {
	defer s.completed("share_code", rid, time.Now(), &err)
	if !s.config.Enabled {
		return out, ErrModuleUnavailable
	}
	if !ValidID(id) || (env != "develop" && env != "trial" && env != "release") {
		return out, command.ErrInvalid
	}
	catalog, err := s.resources(ctx)
	if err != nil {
		return out, err
	}
	version := func() (command.PosterVersion, error) {
		var value command.PosterVersion
		err := s.transaction(ctx, func(db *gorm.DB, now time.Time) error {
			viewer, err := reader(ctx, db, token, now, false)
			if err != nil {
				return err
			}
			if viewer.Restricted {
				return command.ErrForbidden
			}
			post, err := s.publicPostBase(ctx, db, now, id, viewer, catalog)
			if err != nil {
				return err
			}
			value, err = command.PosterSnapshot(ctx, db, "whisper", post.ContentVersion)
			return err
		})
		return value, err
	}
	first, err := version()
	if err != nil {
		return out, err
	}
	if s.shareCodes == nil {
		return out, command.ErrUnavailable
	}
	png, err := s.shareCodes.MiniappCode(ctx, "pages/whispers/detail", strings.ReplaceAll(id, "-", ""), env)
	if err != nil || len(png) == 0 {
		return out, command.ErrUnavailable
	}
	current, err := version()
	if err != nil {
		return out, err
	}
	if current != first {
		return out, command.ErrVersionConflict
	}
	return ShareCode{Image: png, ContentVersion: first.Content, Revision: first.Revision}, nil
}
