package app

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/collectionevent"
)

// registerCollectionEvents 装配正式业务与开发库共用的活动服务。
func (s *serviceSet) registerCollectionEvents(router *gin.Engine, d ServiceDependencies, cfg ServiceConfig) error {
	if cfg.CollectionEvents == nil {
		return nil
	}
	service, err := collectionevent.New(d.StudentDB, d.Logger, cfg.Auth.Command, *cfg.CollectionEvents, cfg.Verification.ReceiptKey,
		func(ctx context.Context, token, rid string) (string, error) {
			me, err := s.auth.Current(ctx, token, rid)
			return me.ID, err
		})
	if err != nil {
		return err
	}
	service.SetBannerMedia(d.Objects, d.Scanner)
	httpapi.RegisterCollectionEvents(router, service)
	return nil
}
