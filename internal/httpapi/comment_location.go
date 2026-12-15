package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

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
		ctx := commentContext(c)
		if commentExperienceV1(c) && kind != "guide" {
			q, parseErr := url.ParseQuery(c.Request.URL.RawQuery)
			raw := q.Get("expected_content_version")
			version, err := strconv.ParseInt(raw, 10, 64)
			if parseErr != nil || err != nil || version < 1 || strconv.FormatInt(version, 10) != raw || len(q) != 1 || len(q["expected_content_version"]) != 1 {
				report(c, command.ErrInvalid)
				return
			}
			ctx = contentquery.WithExpectedCommentVersion(ctx, version)
		} else if c.Request.URL.RawQuery != "" {
			report(c, command.ErrInvalid)
			return
		}
		out, err := read(ctx, token, c.GetString("request_id"), c.Param("target_id"), c.Param("comment_id"))
		if err != nil {
			report(c, err)
			return
		}
		adminResult(c, http.StatusOK, out)
	})
}

type threadReader[T any] interface {
	CommentThread(context.Context, string, string, string, string) (contentquery.CommentThread[T], error)
}

func registerCommentThread[T any](r *gin.Engine, path, parent, root string, service any, report func(*gin.Context, error)) {
	reader, ok := service.(threadReader[T])
	if !ok {
		return
	}
	r.GET("/api/v1/"+path, func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if !commentExperienceV1(c) || c.Request.URL.RawQuery != "" {
			report(c, command.ErrInvalid)
			return
		}
		token, err := whisperBearer(c, false)
		if err != nil {
			report(c, err)
			return
		}
		thread, err := reader.CommentThread(commentContext(c), token, c.GetString("request_id"), c.Param(parent), c.Param(root))
		if err != nil {
			report(c, err)
			return
		}
		adminResult(c, http.StatusOK, thread)
	})
}
