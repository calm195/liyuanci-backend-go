package httpapi

import (
	"net/http"
	"net/url"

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
		query, err := url.ParseQuery(c.Request.URL.RawQuery)
		if err != nil || len(query) != 1 || len(query["env_version"]) != 1 {
			returnInvalid(c)
			return
		}
		code, err := service.ShareCode(c.Request.Context(), token, c.GetString("request_id"), c.Param("post_id"), query.Get("env_version"))
		if err != nil {
			whisperError(c, err)
			return
		}
		adminResult(c, http.StatusOK, code)
	})
}
