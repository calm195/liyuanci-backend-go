package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/feedback"
)

// FeedbackAPI 暴露本人建议及运营工作台独立读写入口。
type FeedbackAPI interface {
	Submit(context.Context, string, string, string, string) (feedback.Receipt, error)
	Own(context.Context, string, string, string) (feedback.OwnDetail, error)
	AdminList(context.Context, string, string, string, int, int) (feedback.AdminPage, error)
	AdminGet(context.Context, string, string, string) (feedback.AdminDetail, error)
	Resolve(context.Context, string, string, string, string, feedback.Resolution) (feedback.AdminDetail, error)
}

// RegisterFeedback 注册反馈入口，权限在领域层重新校验。
func RegisterFeedback(router *gin.Engine, service FeedbackAPI) error {
	if router == nil || service == nil {
		return command.ErrInvalid
	}
	g := router.Group("/api/v1")
	g.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	})
	g.POST("/me/feedback", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		key, ok := idempotency(c)
		if !ok {
			return
		}
		var input struct {
			Body string `json:"body"`
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
		if c.Request.URL.RawQuery != "" || strictJSON(c, &input) != nil {
			adminError(c, command.ErrInvalid)
			return
		}
		out, err := service.Submit(c.Request.Context(), token, key, c.GetString("request_id"), input.Body)
		feedbackResult(c, http.StatusCreated, out, err)
	})
	g.GET("/me/feedback/:id", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok || !feedbackDetailQuery(c) {
			return
		}
		out, err := service.Own(c.Request.Context(), token, c.GetString("request_id"), c.Param("id"))
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/admin/feedback", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		status, page, limit, err := parseFeedbackList(c.Request.URL.RawQuery)
		if err != nil {
			adminError(c, err)
			return
		}
		out, err := service.AdminList(c.Request.Context(), token, c.GetString("request_id"), status, page, limit)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/admin/feedback/:id", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok || !feedbackDetailQuery(c) {
			return
		}
		out, err := service.AdminGet(c.Request.Context(), token, c.GetString("request_id"), c.Param("id"))
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.POST("/admin/feedback/:id/resolve", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok || !feedbackDetailQuery(c) {
			return
		}
		key, ok := idempotency(c)
		if !ok {
			return
		}
		var input feedback.Resolution
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
		if strictJSON(c, &input) != nil {
			adminError(c, command.ErrInvalid)
			return
		}
		out, err := service.Resolve(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), input)
		feedbackResult(c, http.StatusOK, out, err)
	})
	return nil
}

func feedbackDetailQuery(c *gin.Context) bool {
	if c.Request.URL.RawQuery != "" {
		adminError(c, command.ErrInvalid)
		return false
	}
	return true
}

func feedbackResult(c *gin.Context, status int, data any, err error) {
	if err != nil {
		adminError(c, err)
		return
	}
	adminResult(c, status, data)
}

func parseFeedbackList(raw string) (status string, page, limit int, err error) {
	status, page, limit = "pending", 1, 20
	query, err := url.ParseQuery(raw)
	if err != nil {
		return status, page, limit, command.ErrInvalid
	}
	for key, vals := range query {
		if len(vals) != 1 {
			return status, page, limit, command.ErrInvalid
		}
		switch key {
		case "status":
			status = vals[0]
		case "page":
			page, err = strconv.Atoi(vals[0])
		case "limit":
			limit, err = strconv.Atoi(vals[0])
		default:
			return status, page, limit, command.ErrInvalid
		}
		if err != nil {
			return status, page, limit, command.ErrInvalid
		}
	}
	if (status != "pending" && status != "resolved") || page < 1 || page > 1000000 || limit < 1 || limit > 50 {
		return status, page, limit, command.ErrInvalid
	}
	return
}
