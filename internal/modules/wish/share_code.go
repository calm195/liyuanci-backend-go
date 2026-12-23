package wish

import (
	"context"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// ShareCodes 为当前公开引用生成可扫描的微信小程序码 PNG。
type ShareCodes interface {
	MiniappCode(ctx context.Context, page, scene, env string) ([]byte, error)
}

// ShareCode 将 PNG 以 JSON 的 Base64 字节字段返回给小程序。
type ShareCode struct {
	Revision       int64  `json:"revision"`
	ContentVersion int64  `json:"content_version,omitempty"`
	PublicRevision int64  `json:"public_revision,omitempty"`
	Image          []byte `json:"image_base64"`
}

// SetShareCodes 在服务启动前注入微信小程序码供应商。
func (s *Service) SetShareCodes(codes ShareCodes) {
	s.shareCodes = codes
}

// GuideRevision 在同一事务中复核攻略可读性。
type GuideRevision func(context.Context, *gorm.DB, string, string) (int64, error)

// SetGuideRevision 只在启动阶段注入已启用的攻略服务。
func (s *Service) SetGuideRevision(fn GuideRevision) { s.guideRevision = fn }

func sharePage(kind string) string {
	if kind == "story" {
		return "pages/stories/index"
	}
	return "pages/wish-detail/index"
}

type posterTarget struct {
	version           command.PosterVersion
	page, kind, phase string
	eventVersion      int64
}

func posterReader(ctx context.Context, db *gorm.DB, token string, now time.Time) (string, error) {
	actor, err := currentReader(ctx, db, token, now)
	if err != nil {
		return "", err
	}
	muted, banned, err := command.StudentRestrictions(ctx, db, actor, now)
	if err != nil {
		return "", err
	}
	if muted || banned {
		return "", command.ErrForbidden
	}
	return actor, nil
}

// ShareCode 仅允许普通会话为当前公开引用取码。
func (s *Service) ShareCode(ctx context.Context, token, rid, ref, env string) (ShareCode, error) {
	return s.issuePoster(ctx, token, rid, "link", ref, env)
}

// PublicShareCode 允许匿名访问品牌、攻略。只要传入令牌就必须验证。
func (s *Service) PublicShareCode(ctx context.Context, token, rid, kind, id, env string) (ShareCode, error) {
	if kind == "brand" {
		id = "77000000-0000-4000-8000-000000000002"
	} else if kind != "guide" {
		return ShareCode{}, command.ErrInvalid
	}
	return s.issuePoster(ctx, token, rid, kind, id, env)
}

func (s *Service) posterSnapshot(ctx context.Context, token, rid, source, id string) (target posterTarget, err error) {
	err = s.readTransaction(ctx, func(db *gorm.DB, now time.Time) error {
		var actor string
		var e error
		if token != "" || source == "link" {
			actor, e = posterReader(ctx, db, token, now)
			if e != nil {
				return e
			}
		}
		target.kind = source
		var content int64
		switch source {
		case "brand":
			target.page = "pages/index/index"
		case "guide":
			if s.guideRevision == nil {
				return command.ErrNotFound
			}
			target.page = "pages/guides/detail"
			content, e = s.guideRevision(ctx, db, id, actor)
			if e != nil {
				return e
			}
		case "link":
			kind, v, err := s.publicShare(ctx, db, rid, id, now)
			if err != nil {
				return err
			}
			content = v.ContentVersion
			target.page = sharePage(kind)
			target.kind = kind
			if kind == "wish" && v.TaskBoxEventID != "" {
				target.kind = "box"
				target.phase = v.TaskBoxPhase
				target.eventVersion = v.TaskBoxEventVersion
			}
		default:
			return command.ErrInvalid
		}
		target.version, e = command.PosterSnapshot(ctx, db, target.kind, content)
		return e
	})
	return
}

func (s *Service) issuePoster(ctx context.Context, token, rid, source, id, env string) (out ShareCode, err error) {
	defer s.storyReadDone("share.code", rid, time.Now(), &err)
	if !validWishID(id) || (env != "develop" && env != "trial" && env != "release") {
		return out, command.ErrInvalid
	}
	first, err := s.posterSnapshot(ctx, token, rid, source, id)
	if err != nil {
		return out, err
	}
	if s.shareCodes == nil {
		return out, command.ErrUnavailable
	}
	// 网络请求期间不占用数据库连接，返回后重新复核权限、版本和任务盒阶段。
	png, err := s.shareCodes.MiniappCode(ctx, first.page, strings.ReplaceAll(id, "-", ""), env)
	if err != nil || len(png) == 0 {
		return out, command.ErrUnavailable
	}
	latest, err := s.posterSnapshot(ctx, token, rid, source, id)
	if err != nil {
		return out, err
	}
	if latest != first {
		return out, command.ErrVersionConflict
	}
	out.Image = png
	out.Revision = first.version.Revision
	if source == "guide" {
		out.PublicRevision = first.version.Content
	} else {
		out.ContentVersion = first.version.Content
	}
	return out, nil
}
