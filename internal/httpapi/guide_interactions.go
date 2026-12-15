package httpapi

import (
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/guide"
)

// RegisterGuideInteractions 注册攻略的点赞、评论及运营推荐工作台。
func RegisterGuideInteractions(r *gin.Engine, service *guide.Service) {
	registerCommentThread[guide.Comment](r, "guides/:id/comments/:comment_id", "id", "comment_id", service, adminError)
	registerCommentLocation(r, "guide", service.CommentLocation, adminError)
	g := r.Group("/api/v1")
	g.Use(func(c *gin.Context) { c.Header("Cache-Control", "no-store"); c.Next() })
	g.GET("/guides/:id/comments", guideCommentsHandler(service, false))
	g.GET("/guides/:id/comments/:comment_id/replies", guideCommentsHandler(service, true))
	g.POST("/guides/:id/comments", func(c *gin.Context) {
		token, key, ok := guideInteractionCommand(c)
		if !ok {
			return
		}
		var in guide.CommentInput
		raw, err := readWhisperJSON(c)
		if err != nil {
			adminError(c, err)
			return
		}
		defer clear(raw)
		ctx, data, err := unwrapComment(c, commentContext(c), raw)
		if err != nil {
			adminError(c, err)
			return
		}
		if _, e := wishObject(data, []string{"body", "reply_to_comment_id"}); e != nil || json.Unmarshal(data, &in) != nil {
			adminError(c, command.ErrInvalid)
			return
		}
		out, err := service.CreateComment(ctx, token, key, c.GetString("request_id"), c.Param("id"), in)
		guideInteractionResponse(c, out, err)
	})
	g.POST("/guides/:id/comments/:comment_id/withdraw", func(c *gin.Context) {
		token, key, ok := guideInteractionCommand(c)
		if !ok {
			return
		}
		out, err := service.WithdrawComment(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), c.Param("comment_id"))
		guideInteractionResponse(c, out, err)
	})
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		g.Handle(method, "/guides/:id/likes/me", func(c *gin.Context) {
			token, key, ok := guideInteractionCommand(c)
			if !ok {
				return
			}
			out, err := service.SetLike(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), method == http.MethodPut)
			guideInteractionResponse(c, out, err)
		})
	}
	registerGuideCommentOperations(g, service)
	registerGuideRecommendationOperations(g, service)
}

func guideInteractionCommand(c *gin.Context) (token, key string, ok bool) {
	if c.Request.URL.RawQuery != "" {
		adminError(c, command.ErrInvalid)
		return "", "", false
	}
	token, ok = bearer(c)
	if !ok {
		return "", "", false
	}
	key, ok = idempotency(c)
	return
}

func guideInteractionBody(c *gin.Context, value any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	if strictJSON(c, value) != nil {
		adminError(c, command.ErrInvalid)
		return false
	}
	return true
}

func guideInteractionResponse(c *gin.Context, result any, err error) {
	if err != nil {
		adminError(c, err)
		return
	}
	adminResult(c, http.StatusOK, result)
}

func guideCommentsHandler(service *guide.Service, replies bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, err := whisperBearer(c, false)
		if err != nil {
			adminError(c, err)
			return
		}
		cursor, _, limit, err := eventListQuery(c.Request.URL.RawQuery, false)
		if err != nil {
			adminError(c, err)
			return
		}
		var root string
		if replies {
			root = c.Param("comment_id")
		}
		out, err := service.ListComments(commentContext(c), token, c.GetString("request_id"), c.Param("id"), root, cursor, limit)
		guideInteractionResponse(c, out, err)
	}
}

func registerGuideCommentOperations(g *gin.RouterGroup, service *guide.Service) {
	g.GET("/admin/guide-comment-reviews", adminGuideCommentsHandler(service, "review"))
	g.GET("/admin/guide-comment-governance", adminGuideCommentsHandler(service, "governance"))
	g.POST("/admin/guide-comment-reviews/:id/decision", func(c *gin.Context) {
		token, key, ok := guideInteractionCommand(c)
		if !ok {
			return
		}
		var in guide.CommentDecision
		if !guideInteractionBody(c, &in) {
			return
		}
		out, err := service.DecideComment(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), in)
		guideInteractionResponse(c, out, err)
	})
	g.PUT("/admin/guide-comment-governance/:id/visibility", func(c *gin.Context) {
		token, key, ok := guideInteractionCommand(c)
		if !ok {
			return
		}
		var in guide.CommentVisibilityInput
		if !guideInteractionBody(c, &in) {
			return
		}
		out, err := service.SetCommentVisibility(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), in)
		guideInteractionResponse(c, out, err)
	})
}

func adminGuideCommentsHandler(service *guide.Service, mode string) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		cursor, status, limit, err := eventListQuery(c.Request.URL.RawQuery, mode == "review")
		if err != nil {
			adminError(c, err)
			return
		}
		out, err := service.ListAdminComments(c.Request.Context(), token, mode, status, cursor, limit)
		guideInteractionResponse(c, out, err)
	}
}

func registerGuideRecommendationOperations(g *gin.RouterGroup, service *guide.Service) {
	g.GET("/admin/guide-recommendations", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		cursor, limit, filters, err := recommendationListQuery(c.Request.URL.RawQuery)
		if err != nil {
			adminError(c, err)
			return
		}
		out, err := service.SearchRecommendations(c.Request.Context(), token, cursor, limit, filters)
		guideInteractionResponse(c, out, err)
	})
	g.PUT("/admin/guide-recommendations", func(c *gin.Context) {
		token, key, ok := guideInteractionCommand(c)
		if !ok {
			return
		}
		var in guide.RecommendationSettingsInput
		if !guideInteractionBody(c, &in) {
			return
		}
		out, err := service.SaveRecommendationSettings(c.Request.Context(), token, key, c.GetString("request_id"), in)
		guideInteractionResponse(c, out, err)
	})
	g.PUT("/admin/guide-recommendations/:id", func(c *gin.Context) {
		token, key, ok := guideInteractionCommand(c)
		if !ok {
			return
		}
		var in guide.RecommendationInput
		if !guideInteractionBody(c, &in) {
			return
		}
		out, err := service.SetRecommendation(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), in)
		guideInteractionResponse(c, out, err)
	})
}

func recommendationListQuery(raw string) (string, int, guide.RecommendationFilters, error) {
	var filters guide.RecommendationFilters
	query, err := url.ParseQuery(raw)
	if err != nil {
		return "", 0, filters, command.ErrInvalid
	}
	for name, field := range map[string]*string{
		"keyword": &filters.Keyword, "category": &filters.Category, "scope": &filters.Scope,
	} {
		if values, ok := query[name]; ok {
			if len(values) != 1 {
				return "", 0, filters, command.ErrInvalid
			}
			*field = values[0]
			query.Del(name)
		}
	}
	cursor, _, limit, err := eventListQuery(query.Encode(), false)
	return cursor, limit, filters, err
}
