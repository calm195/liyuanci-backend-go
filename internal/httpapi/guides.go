package httpapi

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/guide"
)

// RegisterGuides 注册攻略公开浏览、本人创作及运营审核。
func RegisterGuides(router *gin.Engine, service *guide.Service) {
	g := router.Group("/api/v1", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	})
	g.GET("/guides", func(c *gin.Context) {
		token, ok := optionalStoryToken(c)
		if !ok {
			return
		}
		next, filters, limit, ok := guideListQuery(c, "category", "keyword")
		if !ok {
			return
		}
		out, err := service.PublicGuides(c.Request.Context(), token, c.GetString("request_id"),
			filters["category"], filters["keyword"], next, limit)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/guides/recommendations", func(c *gin.Context) {
		token, ok := optionalStoryToken(c)
		if !ok {
			return
		}
		out, err := service.Recommendations(c.Request.Context(), token, c.GetString("request_id"))
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/guides/:id", func(c *gin.Context) {
		token, ok := optionalStoryToken(c)
		if !ok {
			return
		}
		out, err := service.PublicGuide(c.Request.Context(), token, c.GetString("request_id"), c.Param("id"))
		feedbackResult(c, http.StatusOK, out, err)
	})
	registerGuideDrafts(g, service)
	registerGuideImages(g, service)
	registerGuideReview(g.Group("/admin"), service)
}

func guideListQuery(c *gin.Context, supported ...string) (next string, filters map[string]string, limit int, ok bool) {
	q, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		adminError(c, command.ErrInvalid)
		return "", nil, 0, false
	}
	filters = make(map[string]string, len(supported))
	for _, filter := range supported {
		if values, exists := q[filter]; exists {
			if len(values) != 1 {
				adminError(c, command.ErrInvalid)
				return "", nil, 0, false
			}
			filters[filter] = values[0]
			q.Del(filter)
		}
	}
	next, _, limit, err = eventListQuery(q.Encode(), false)
	if err != nil {
		adminError(c, err)
		return "", nil, 0, false
	}
	return next, filters, limit, true
}

func registerGuideDrafts(g *gin.RouterGroup, service *guide.Service) {
	g.GET("/me/guides", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		next, _, limit, ok := guideListQuery(c)
		if !ok {
			return
		}
		out, err := service.OwnDrafts(c.Request.Context(), token, c.GetString("request_id"), next, limit)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/me/guides/:id", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		out, err := service.OwnDraft(c.Request.Context(), token, c.GetString("request_id"), c.Param("id"))
		feedbackResult(c, http.StatusOK, out, err)
	})
	save := func(c *gin.Context) {
		type draftRequest struct {
			Title           *string  `json:"title"`
			Body            *string  `json:"body"`
			Category        string   `json:"category"`
			ImageIDs        []string `json:"image_ids"`
			ExpectedVersion *int64   `json:"expected_version"`
		}
		token, key, in, ok := eventCommandInput[draftRequest](c)
		if !ok {
			return
		}
		if in.Title == nil || in.Body == nil || (c.Request.Method == http.MethodPut) != (in.ExpectedVersion != nil) {
			adminError(c, command.ErrInvalid)
			return
		}
		draft := guide.DraftInput{Title: *in.Title, Body: *in.Body, Category: in.Category, ImageIDs: in.ImageIDs}
		if in.ExpectedVersion != nil {
			draft.ExpectedVersion = *in.ExpectedVersion
		}
		out, err := service.SaveDraft(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), draft)
		feedbackResult(c, createOrUpdateStatus(c), out, err)
	}
	g.POST("/me/guides", save)
	g.PUT("/me/guides/:id/draft", save)
	for _, route := range []struct{ method, path, action string }{
		{http.MethodPost, "/me/guides/:id/submissions", "submit"},
		{http.MethodPost, "/me/guides/:id/submissions/:attempt/withdraw", "withdraw"},
		{http.MethodDelete, "/me/guides/:id", "delete"},
	} {
		g.Handle(route.method, route.path, func(c *gin.Context) {
			token, key, in, ok := eventCommandInput[guide.VersionInput](c)
			if !ok {
				return
			}
			out, err := service.ApplyDraftAction(c.Request.Context(), token, key, c.GetString("request_id"),
				c.Param("id"), c.Param("attempt"), route.action, in)
			if route.action == "delete" {
				feedbackResult(c, http.StatusOK, gin.H{"id": out.ID, "version": out.Version, "status": out.Status}, err)
				return
			}
			feedbackResult(c, http.StatusOK, out, err)
		})
	}
}

func registerGuideImages(g *gin.RouterGroup, service *guide.Service) {
	g.POST("/guide-images", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		key, ok := idempotency(c)
		if !ok {
			return
		}
		data, media, err := readImageUpload(c, guide.ImageMaxBytes)
		defer clear(data)
		if err != nil {
			adminError(c, err)
			return
		}
		out, err := service.UploadImage(c.Request.Context(), token, key, c.GetString("request_id"), media, data)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/guide-images/:id", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		out, err := service.OwnImage(c.Request.Context(), token, c.GetString("request_id"), c.Param("id"))
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.POST("/guide-images/:id/retry", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		out, err := service.RetryImage(c.Request.Context(), token, c.GetString("request_id"), c.Param("id"))
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/guide-images/:id/:variant", func(c *gin.Context) {
		guideID, attemptID, ok := guideImageScope(c.Request.URL)
		if !ok {
			adminError(c, command.ErrNotFound)
			return
		}
		token, ok := optionalStoryToken(c)
		if !ok {
			return
		}
		data, err := service.ReadImage(c.Request.Context(), token, c.GetString("request_id"), c.Param("id"),
			c.Param("variant"), guideID, attemptID)
		defer clear(data)
		if err != nil {
			adminError(c, err)
			return
		}
		c.Header("X-Content-Type-Options", "nosniff")
		replyImageBytes(c, data)
	})
}

func guideImageScope(location *url.URL) (guideID, attemptID string, ok bool) {
	if location.RawPath != "" || location.ForceQuery {
		return "", "", false
	}
	if location.RawQuery == "" {
		return "", "", true
	}
	// UUID 的正式表示不需要 URL 转义，只接受一个原样的授权参数。
	name, id, found := strings.Cut(location.RawQuery, "=")
	if !found || len(id) != 36 || strings.ContainsAny(id, "&;%+=") {
		return "", "", false
	}
	switch name {
	case "guide_id":
		return id, "", true
	case "attempt_id":
		return "", id, true
	}
	return "", "", false
}

func registerGuideReview(g *gin.RouterGroup, service *guide.Service) {
	g.GET("/guide-reviews", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		next, filters, limit, ok := guideListQuery(c, "status")
		if !ok {
			return
		}
		out, err := service.AdminReviews(c.Request.Context(), token, filters["status"], next, limit)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/guide-reviews/:id", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		out, err := service.AdminReview(c.Request.Context(), token, c.Param("id"))
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.POST("/guide-reviews/:id/decision", func(c *gin.Context) {
		token, key, in, ok := eventCommandInput[guide.ReviewDecision](c)
		if !ok {
			return
		}
		out, err := service.DecideReview(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), in)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/guide-governance", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		next, filters, limit, ok := guideListQuery(c, "visibility")
		if !ok {
			return
		}
		out, err := service.Governance(c.Request.Context(), token, filters["visibility"], next, limit)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/guide-governance/:id", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		out, err := service.ReadGovernance(c.Request.Context(), token, c.Param("id"))
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/guide-governance/:id/images/:image_id/:variant", func(c *gin.Context) {
		if location := c.Request.URL; location.RawPath != "" || location.RawQuery != "" || location.ForceQuery {
			adminError(c, command.ErrNotFound)
			return
		}
		token, ok := bearer(c)
		if !ok {
			return
		}
		data, err := service.ReadGovernanceImage(c.Request.Context(), token, c.Param("id"), c.Param("image_id"), c.Param("variant"))
		defer clear(data)
		if err != nil {
			adminError(c, err)
			return
		}
		c.Header("X-Content-Type-Options", "nosniff")
		replyImageBytes(c, data)
	})
	g.PUT("/guide-governance/:id/visibility", func(c *gin.Context) {
		token, key, in, ok := eventCommandInput[guide.VisibilityInput](c)
		if !ok {
			return
		}
		out, err := service.SetVisibility(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), in)
		feedbackResult(c, http.StatusOK, out, err)
	})
}
