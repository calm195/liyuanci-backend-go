package httpapi

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

func registerCommentLocation[T any](r *gin.Engine, kind string, read func(context.Context, string, string, string, string) (contentquery.CommentLocation[T], error), report func(*gin.Context, error)) {
	r.GET("/api/v1/me/comment-locations/"+kind+"/:target_id/:comment_id", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		token, err := whisperBearer(c, true)
		if err != nil {
			report(c, err)
			return
		}
		if c.Request.URL.RawQuery != "" {
			report(c, command.ErrInvalid)
			return
		}
		out, err := read(c.Request.Context(), token, c.GetString("request_id"), c.Param("target_id"), c.Param("comment_id"))
		if err != nil {
			report(c, err)
			return
		}
		adminResult(c, http.StatusOK, out)
	})
}
