package httpapi

import (
	"context"
	"net/http"
	"net/url"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

// RegisterHashtags 提供独立的三来源公开标签列表，严格校验筛选条件与可选会话。
func RegisterHashtags(r *gin.Engine, read func(context.Context, string, string, string, string, int) (wish.HashtagPage, error)) {
	r.GET("/api/v1/content/hashtags", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		params, e := url.ParseQuery(c.Request.URL.RawQuery)
		if e != nil || len(params["tag"]) != 1 {
			adminError(c, command.ErrInvalid)
			return
		}
		page, e := wishPageQuery(c, []string{"tag", "cursor", "limit"}, 50)
		if e != nil {
			adminError(c, e)
			return
		}
		token, e := whisperBearer(c, false)
		if e != nil {
			whisperError(c, e)
			return
		}
		result, e := read(c.Request.Context(), token, c.GetString("request_id"), params.Get("tag"), page.Cursor, page.Limit)
		if e != nil {
			adminError(c, e)
			return
		}
		adminResult(c, http.StatusOK, result)
	})
}
