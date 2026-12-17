package app

import (
	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/collectionevent"
	"github.com/calm195/liyuanci-backend-go/internal/modules/studentauth"
)

// registerCollectionEvents 装配正式业务与开发库共用的活动服务。
func (s *serviceSet) registerCollectionEvents(router *gin.Engine, d ServiceDependencies, cfg ServiceConfig) error {
	if cfg.CollectionEvents == nil {
		return nil
	}
	service, err := collectionevent.New(d.StudentDB, d.Logger, cfg.Auth.Command, *cfg.CollectionEvents, cfg.Verification.ReceiptKey, studentauth.AuthorizeRead)
	if err != nil {
		return err
	}
	service.SetBannerMedia(d.Objects, d.Scanner)
	httpapi.RegisterCollectionEvents(router, service)
	return nil
}
