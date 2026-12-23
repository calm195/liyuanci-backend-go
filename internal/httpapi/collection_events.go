package httpapi

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/collectionevent"
)

// RegisterCollectionEvents 注册首页轮播、活动渠道和独立收件工作台。
func RegisterCollectionEvents(router *gin.Engine, service *collectionevent.Service) {
	g := router.Group("/api/v1", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	})
	g.GET("/home/banners", func(c *gin.Context) {
		out, err := service.Banners(c.Request.Context(), "", false)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/home/banners/:id", func(c *gin.Context) {
		out, err := service.PublicBanner(c.Request.Context(), c.Param("id"))
		feedbackResult(c, http.StatusOK, out, err)
	})
	registerPublicBannerMedia(g, service)
	registerShareConfig(g, service)
	readPublicEvent := func(c *gin.Context) {
		out, err := service.PublicEvent(c.Request.Context(), c.Param("id"))
		feedbackResult(c, http.StatusOK, out, err)
	}
	g.GET("/events/:id", readPublicEvent)
	g.GET("/events/:id/external-target", readPublicEvent)
	g.POST("/events/:id/submissions", func(c *gin.Context) {
		token, key, in, ok := eventCommandInput[collectionevent.SubmissionInput](c)
		if !ok {
			return
		}
		out, err := service.Submit(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), in)
		feedbackResult(c, http.StatusCreated, out, err)
	})
	g.GET("/me/event-submission-groups", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		next, _, limit, err := eventListQuery(c.Request.URL.RawQuery, false)
		if err != nil {
			adminError(c, err)
			return
		}
		out, err := service.MyGroups(c.Request.Context(), token, c.GetString("request_id"), next, limit)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/me/event-submission-groups/:event_id/submissions", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		q, err := url.ParseQuery(c.Request.URL.RawQuery)
		if err != nil || len(q["group_token"]) != 1 {
			adminError(c, command.ErrInvalid)
			return
		}
		group := q.Get("group_token")
		q.Del("group_token")
		next, _, limit, err := eventListQuery(q.Encode(), false)
		if err != nil {
			adminError(c, err)
			return
		}
		out, err := service.MyGroupSubmissions(c.Request.Context(), token, c.GetString("request_id"), c.Param("event_id"), group, next, limit)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/me/event-submissions", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		next, _, limit, err := eventListQuery(c.Request.URL.RawQuery, false)
		if err != nil {
			adminError(c, err)
			return
		}
		out, err := service.MySubmissions(c.Request.Context(), token, c.GetString("request_id"), next, limit)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/me/event-submissions/:id", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		out, err := service.MySubmission(c.Request.Context(), token, c.GetString("request_id"), c.Param("id"))
		feedbackResult(c, http.StatusOK, out, err)
	})
	registerCollectionOperations(g.Group("/admin"), service)
}

func registerCollectionOperations(g *gin.RouterGroup, service *collectionevent.Service) {
	g.GET("/home/banners", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		out, err := service.Banners(c.Request.Context(), token, true)
		feedbackResult(c, http.StatusOK, out, err)
	})
	registerAdminBannerMedia(g, service)
	for _, item := range []struct{ route, view string }{
		{"/events", "configuration"},
		{"/home/banner-events", "banner"},
		{"/event-submission-events", "submissions"},
	} {
		g.GET(item.route, func(c *gin.Context) {
			token, ok := bearer(c)
			if !ok {
				return
			}
			next, _, limit, err := eventListQuery(c.Request.URL.RawQuery, false)
			if err != nil {
				adminError(c, err)
				return
			}
			out, err := service.AdminEvents(c.Request.Context(), token, item.view, next, limit)
			feedbackResult(c, http.StatusOK, out, err)
		})
	}
	saveBanner := func(c *gin.Context) {
		token, key, in, ok := eventCommandInput[collectionevent.BannerInput](c)
		if !ok {
			return
		}
		out, err := service.SaveBanner(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), in)
		feedbackResult(c, createOrUpdateStatus(c), out, err)
	}
	g.POST("/home/banners", saveBanner)
	g.PATCH("/home/banners/:id", saveBanner)
	g.DELETE("/home/banners/:id", func(c *gin.Context) {
		token, key, in, ok := eventCommandInput[collectionevent.DeleteInput](c)
		if !ok {
			return
		}
		out, err := service.DeleteBanner(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), in)
		feedbackResult(c, http.StatusOK, out, err)
	})
	saveEvent := func(c *gin.Context) {
		token, key, in, ok := eventCommandInput[collectionevent.EventInput](c)
		if !ok {
			return
		}
		out, err := service.SaveEvent(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), in)
		feedbackResult(c, createOrUpdateStatus(c), out, err)
	}
	g.POST("/events", saveEvent)
	g.PATCH("/events/:id", saveEvent)
	g.DELETE("/events/:id", func(c *gin.Context) {
		token, key, in, ok := eventCommandInput[collectionevent.DeleteInput](c)
		if !ok {
			return
		}
		out, err := service.DeleteEvent(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), in)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/events/:id/submissions", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		next, status, limit, err := eventListQuery(c.Request.URL.RawQuery, true)
		if err != nil {
			adminError(c, err)
			return
		}
		out, err := service.AdminSubmissions(c.Request.Context(), token, c.Param("id"), status, next, limit)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/events/:id/submissions/:sid", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		out, err := service.AdminSubmission(c.Request.Context(), token, c.Param("id"), c.Param("sid"))
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.PATCH("/events/:id/submissions/:sid", func(c *gin.Context) {
		token, key, in, ok := eventCommandInput[collectionevent.StatusInput](c)
		if !ok {
			return
		}
		out, err := service.SetStatus(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), c.Param("sid"), in)
		feedbackResult(c, http.StatusOK, out, err)
	})
}

func eventCommandInput[T any](c *gin.Context) (token, key string, in T, ok bool) {
	token, ok = bearer(c)
	if !ok {
		return
	}
	key, ok = idempotency(c)
	if !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	if !feedbackDetailQuery(c) {
		return token, key, in, false
	}
	if strictJSON(c, &in) != nil {
		adminError(c, command.ErrInvalid)
		return token, key, in, false
	}
	return
}

func createOrUpdateStatus(c *gin.Context) int {
	if c.Request.Method == http.MethodPost {
		return http.StatusCreated
	}
	return http.StatusOK
}

func eventListQuery(raw string, filter bool) (next, status string, limit int, err error) {
	limit = 20
	q, err := url.ParseQuery(raw)
	if err != nil {
		return "", "", 0, command.ErrInvalid
	}
	for key, values := range q {
		if len(values) != 1 {
			return "", "", 0, command.ErrInvalid
		}
		switch key {
		case "cursor":
			next = values[0]
		case "status":
			if !filter {
				return "", "", 0, command.ErrInvalid
			}
			status = values[0]
		case "limit":
			limit, err = strconv.Atoi(values[0])
			if err != nil || limit < 1 || limit > 50 {
				return "", "", 0, command.ErrInvalid
			}
		default:
			return "", "", 0, command.ErrInvalid
		}
	}
	return
}
