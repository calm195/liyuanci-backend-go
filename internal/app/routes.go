package app

import (
	"context"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
)

// newServiceRouter 先构造完整业务服务集合，再一次注册路由；失败不返回半套入口。
// 服务构造与HTTP注册分文件维护，宿主仍负责资源关闭和监听生命周期。
func newServiceRouter(d ServiceDependencies, cfg ServiceConfig, middleware ...gin.HandlerFunc) (out *gin.Engine, err error) {
	if d.Logger == nil {
		return nil, command.ErrInvalid
	}
	defer finish(d.Logger, "service_routes", time.Now(), &err)
	s, e := buildServices(d, cfg)
	if e != nil {
		return nil, e
	}
	router := httpapi.New(d.Logger, d.Ready)
	router.Use(middleware...)
	router.Use(httpapi.WishIdentityWithTaskBox(cfg.TaskBox))
	router.Use(httpapi.CommentExperience(d.Objects, func() httpapi.CommentSwitches {
		return httpapi.CommentSwitches{
			Wish:    s.wishes != nil && d.PublicContent != nil && d.PublicContent.whispers != nil,
			Whisper: d.PublicContent != nil && d.PublicContent.whispers != nil && d.PublicContent.whispers.CommentsEnabled(),
			Guide:   cfg.GuideSubmissionsPaused != nil,
		}
	}))
	if d.MediaUploads != nil {
		s.registerMediaUploads(router, d)
	}
	if d.Media != nil {
		d.Media.register(router)
	}
	if e = s.registerWishImages(router); e != nil {
		return nil, e
	}
	if s.accountDeletion != nil {
		if e = httpapi.RegisterPrivacy(router, s.accountDeletion); e != nil {
			return nil, e
		}
	}
	if s.evidenceDeletion != nil {
		if e = httpapi.RegisterEvidenceDeletion(router, s.evidenceDeletion); e != nil {
			return nil, e
		}
	}
	if s.crisisReviews != nil {
		if e = httpapi.RegisterCrisis(router, s.crisisReviews); e != nil {
			return nil, e
		}
	}
	if e = httpapi.RegisterContentPublishingPolicy(router, s.publishingPolicy); e != nil {
		return nil, e
	}
	if e = httpapi.RegisterDictionaries(router, s.dictionaries); e != nil {
		return nil, e
	}
	if e = httpapi.RegisterRandomProfiles(router, s.randomProfiles); e != nil {
		return nil, e
	}
	if e = httpapi.RegisterModuleGuide(router, s.guide); e != nil {
		return nil, e
	}
	if s.avatars {
		if e = httpapi.RegisterAvatar(router, s.auth); e != nil {
			return nil, e
		}
	}
	if e = httpapi.RegisterStudent(router, s.auth); e != nil {
		return nil, e
	}
	if e = httpapi.RegisterStudentCards(router, s.cards, cfg.Card.MaxBytes); e != nil {
		return nil, e
	}
	if e = httpapi.RegisterVerification(router, s.students, s.reviews); e != nil {
		return nil, e
	}
	if s.wishes != nil {
		publicContent := d.PublicContent
		if publicContent == nil {
			publicContent = &PublicContentOptions{}
		}
		if e = publicContent.register(router, s.wishes, cfg.Wish.MaxStoryBytes > 0); e != nil {
			return nil, e
		}
		if e = registerContentInteractions(router, publicContent, s, d, cfg); e != nil {
			return nil, e
		}
		httpapi.RegisterWishSupport(router, s.wishes.SetSupport)
		httpapi.RegisterWishComments(router, s.wishes)
		if s.collectionEvents != nil {
			httpapi.RegisterPublicShareCodes(router, s.wishes, cfg.GuideSubmissionsPaused != nil)
		}
		httpapi.RegisterTaskBox(router, s.wishes)
		httpapi.RegisterCommentIdentities(router, s.wishes)
		if e = httpapi.RegisterWishes(router, s.wishes); e != nil {
			return nil, e
		}
		if e = httpapi.RegisterPublicProfile(router, s.wishes); e != nil {
			return nil, e
		}
		if e = httpapi.RegisterApplications(router, s.wishes); e != nil {
			return nil, e
		}
	}
	if s.chats != nil {
		if e = httpapi.RegisterFeedback(router, s.feedback); e != nil {
			return nil, e
		}
		httpapi.RegisterNotificationSummary(router, s.chats.NotificationSummary)
		if e = httpapi.RegisterCare(router, s.chats); e != nil {
			return nil, e
		}
		if e = httpapi.RegisterChat(router, s.chats); e != nil {
			return nil, e
		}
	}
	if s.wishes != nil && cfg.Wish.MaxStoryBytes > 0 {
		if e = httpapi.RegisterStories(router, s.wishes); e != nil {
			return nil, e
		}
	}
	if s.contentReviews != nil {
		if e = httpapi.RegisterModeration(router, s.contentReviews); e != nil {
			return nil, e
		}
		if s.wishes != nil {
			if e = httpapi.RegisterAdminWishContent(router, s.contentReviews, s.wishes); e != nil {
				return nil, e
			}
		}
	}
	if s.studentResources != nil {
		httpapi.RegisterCommentHistory(router, s.studentResources, s.historyProvider(d, cfg))
		if e = httpapi.RegisterResources(router, s.studentResources, s.adminResources); e != nil {
			return nil, e
		}
	}
	if s.studentSafety != nil {
		if e = httpapi.RegisterSafety(router, s.studentSafety, s.adminSafety); e != nil {
			return nil, e
		}
	}
	if s.matchmaking != nil {
		if e = httpapi.RegisterMatchmaking(router, s.matchmaking); e != nil {
			return nil, e
		}
	}
	if s.collectionEvents != nil {
		httpapi.RegisterCollectionEvents(router, s.collectionEvents)
	}
	if e = s.registerGuides(router, d, cfg); e != nil {
		return nil, e
	}
	return router, nil
}

func (s *serviceSet) registerMediaUploads(router *gin.Engine, d ServiceDependencies) {
	uploads := *d.MediaUploads
	if s.wishes != nil {
		uploads.CheckBox = s.wishes.CheckBoxImage
	}
	// 运行依赖可能在注册路由后才完成装配。仅新签发检查用途，旧票据仍交给原上传命令核实。
	uploads.ReserveStudent = func(ctx context.Context, token, rid, purpose, key string, expires time.Time) error {
		switch purpose {
		case "wish":
			if s.wishes == nil || !s.wishes.ImagesEnabled() {
				return command.ErrNotFound
			}
		case "whisper":
			if d.PublicContent == nil || d.PublicContent.whispers == nil || !d.PublicContent.whispers.ImagesEnabled() {
				return command.ErrNotFound
			}
		}
		return s.auth.ReserveMediaUpload(ctx, token, rid, purpose, key, expires)
	}
	uploads.Register(router, func(ctx context.Context, token, rid, scope string) error {
		switch scope {
		case "resource":
			if s.adminResources == nil {
				return command.ErrNotFound
			}
			_, err := s.adminResources.ReadSubmissionQR(ctx, token, rid, true)
			return err
		case "random_avatar":
			return s.randomProfiles.AuthorizeAvatarUpload(ctx, token)
		case "banner_asset":
			if s.collectionEvents == nil {
				return command.ErrNotFound
			}
			return s.collectionEvents.AuthorizeBannerUpload(ctx, token)
		default:
			me, err := s.auth.Current(ctx, token, rid)
			if err != nil {
				return err
			}
			if scope == "avatar" && (!s.avatars || !slices.Contains(me.AllowedActions, "putMeProfile")) {
				return command.ErrForbidden
			}
			return nil
		}
	})
}
