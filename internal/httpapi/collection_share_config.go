package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/collectionevent"
)

func shareRevision(value string) (int64, bool) {
	n, err := strconv.ParseInt(value, 10, 64)
	return n, err == nil && n > 0 && strconv.FormatInt(n, 10) == value
}

// RegisterPublicShareConfig 为独立树洞及组合服务提供相同的公开配置和主图，不注册管理接口。
func RegisterPublicShareConfig(g *gin.RouterGroup, service *collectionevent.Service) {
	g = g.Group("", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	})
	g.GET("/share-config", func(c *gin.Context) {
		if !feedbackDetailQuery(c) {
			return
		}
		out, err := service.PublishedShareConfig(c.Request.Context())
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/share-config/images/:image_asset_id", func(c *gin.Context) {
		query, err := url.ParseQuery(c.Request.URL.RawQuery)
		revision, ok := shareRevision(query.Get("revision"))
		if err != nil || len(query) != 1 || len(query["revision"]) != 1 || !ok {
			adminError(c, command.ErrInvalid)
			return
		}
		out, err := service.PublishedShareImage(c.Request.Context(), c.Param("image_asset_id"), revision)
		bannerImageResult(c, out, err)
	})
}

func registerShareConfig(g *gin.RouterGroup, service *collectionevent.Service) {
	RegisterPublicShareConfig(g, service)
	admin := g.Group("/admin/share-config")
	admin.GET("", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok || !feedbackDetailQuery(c) {
			return
		}
		out, err := service.ShareSettings(c.Request.Context(), token)
		feedbackResult(c, http.StatusOK, out, err)
	})
	admin.GET("/history", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		next, _, limit, err := eventListQuery(c.Request.URL.RawQuery, false)
		if err != nil {
			adminError(c, err)
			return
		}
		out, err := service.ShareHistory(c.Request.Context(), token, next, limit)
		feedbackResult(c, http.StatusOK, out, err)
	})
	admin.GET("/history/:revision", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok || !feedbackDetailQuery(c) {
			return
		}
		revision, ok := shareRevision(c.Param("revision"))
		if !ok {
			adminError(c, command.ErrInvalid)
			return
		}
		out, err := service.ShareHistoryDetail(c.Request.Context(), token, revision)
		feedbackResult(c, http.StatusOK, out, err)
	})
	admin.PUT("/draft", shareWriteHandler(service, "save_draft"))
	admin.POST("/publish", shareWriteHandler(service, "publish"))
	admin.POST("/rollback", shareWriteHandler(service, "rollback"))
}

func shareWriteHandler(service *collectionevent.Service, action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, key, in, ok := eventCommandInput[collectionevent.ShareWrite](c)
		if !ok {
			return
		}
		out, err := service.ChangeShareConfig(c.Request.Context(), token, key, c.GetString("request_id"), action, in)
		var field *collectionevent.ShareFieldError
		if errors.As(err, &field) {
			status, code, message := http.StatusBadRequest, "VALIDATION_FAILED", "请检查配置字段"
			if errors.Is(err, command.ErrContentReview) {
				status, code, message = http.StatusUnprocessableEntity, "CONTENT_REVIEW_REQUIRED", "请调整配置文案"
			}
			c.AbortWithStatusJSON(status, gin.H{
				"code": status, "error_code": code, "message": message, "field": field.Field, "request_id": c.GetString("request_id"),
			})
			return
		}
		feedbackResult(c, http.StatusOK, out, err)
	}
}
