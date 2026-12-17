package httpapi

import (
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
	"github.com/gin-gonic/gin"
	"net/url"
)

// RegisterCommentHistory 保持旧本人评论列表独立，聚合请求仅接受来源和分页参数。
func RegisterCommentHistory(r *gin.Engine, s *resourceplaza.Service, provider func() map[string]resourceplaza.HistoryProjector) {
	r.GET("/api/v1/me/comment-history", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		token, ok := bearer(c)
		if !ok {
			return
		}
		query, e := url.ParseQuery(c.Request.URL.RawQuery)
		if e != nil || len(query["source"]) > 1 || len(c.Request.URL.RawQuery) > 8192 {
			resourceError(c, command.ErrInvalid)
			return
		}
		source := query.Get("source")
		if !query.Has("source") {
			source = "all"
		}
		query.Del("source")
		next, _, limit, e := eventListQuery(query.Encode(), false)
		if e != nil {
			resourceError(c, e)
			return
		}
		var readers map[string]resourceplaza.HistoryProjector
		if provider != nil {
			readers = provider()
		}
		out, e := s.CommentHistory(c.Request.Context(), token, c.GetString("request_id"), resourceplaza.Query{Scope: source, Limit: limit, Cursor: next}, readers)
		if e != nil {
			resourceError(c, e)
			return
		}
		adminResult(c, 200, out)
	})
}
