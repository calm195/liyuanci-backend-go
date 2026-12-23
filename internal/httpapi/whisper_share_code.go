package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
)

func RegisterWhisperShareCode(router *gin.Engine, service *whisper.Service) {
	router.GET("/api/v1/whispers/posts/:post_id/share-code", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		token, ok := bearer(c)
		if !ok {
			return
		}
		ctx, env, ok := posterRequest(c, "whisper")
		if !ok {
			return
		}
		code, err := service.ShareCode(ctx, token, c.GetString("request_id"), c.Param("post_id"), env)
		if err != nil {
			whisperError(c, err)
			return
		}
		if len(c.Request.Header.Values("X-Share-Config-Revision")) == 0 {
			adminResult(c, http.StatusOK, gin.H{"image_base64": code.Image, "content_version": code.ContentVersion})
			return
		}
		adminResult(c, http.StatusOK, code)
	})
}
