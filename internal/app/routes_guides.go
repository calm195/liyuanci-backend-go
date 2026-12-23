package app

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/guide"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
)

// registerGuides 组装攻略媒体及内容复核，并注册读写边界。
func (s *serviceSet) registerGuides(router *gin.Engine, d ServiceDependencies, cfg ServiceConfig) error {
	if cfg.GuideSubmissionsPaused == nil {
		return nil
	}
	var imageCheck = d.PublicImage
	if d.Media != nil {
		imageCheck = d.Media.checkGuide
	}
	wordlists := new(moderation.ActivityTextChecker)
	service, err := guide.New(d.StudentDB, d.Logger, cfg.Auth.Command, cfg.Verification.ReceiptKey,
		func(ctx context.Context, token, rid string) (string, error) {
			me, err := s.auth.Current(ctx, token, rid)
			return me.ID, err
		}, d.PublicText, imageCheck, wordlists.ScanReview, *cfg.GuideSubmissionsPaused)
	if err != nil {
		return err
	}
	if s.wishes != nil {
		s.wishes.SetGuideRevision(service.ShareRevision)
	}
	httpapi.RegisterGuides(router, service)
	httpapi.RegisterGuideInteractions(router, service)
	return nil
}
