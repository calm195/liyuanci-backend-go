package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/url"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
)

type submissionQRAPI interface {
	ReadSubmissionQR(context.Context, string, string, bool) (resourceplaza.SubmissionQR, error)
	SubmissionQRImage(context.Context, int64, string) ([]byte, error)
	ReplaceSubmissionQR(context.Context, string, string, string, int64, string, io.Reader) (resourceplaza.SubmissionQR, error)
}

func registerSubmissionQR(router *gin.Engine, student, admin ResourcesAPI) {
	public, okPublic := student.(submissionQRAPI)
	operator, okAdmin := admin.(submissionQRAPI)
	if !okPublic || !okAdmin {
		return
	}
	group := router.Group("/api/v1", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
	})
	read := func(service submissionQRAPI, private bool) gin.HandlerFunc {
		return func(c *gin.Context) {
			var token string
			if private {
				var ok bool
				token, ok = bearer(c)
				if !ok {
					return
				}
			}
			out, err := service.ReadSubmissionQR(c.Request.Context(), token, c.GetString("request_id"), private)
			if err != nil {
				resourceError(c, err)
				return
			}
			adminResult(c, http.StatusOK, out)
		}
	}
	group.GET("/resource-submission-qr", read(public, false))
	group.GET("/admin/resource-submission-qr", read(operator, true))
	group.GET("/resource-submission-qr/images/:version", func(c *gin.Context) {
		version, err := resourceplaza.Integer(c.Param("version"), false)
		if err != nil {
			resourceError(c, err)
			return
		}
		png, err := public.SubmissionQRImage(c.Request.Context(), version, c.GetString("request_id"))
		if err != nil {
			resourceError(c, err)
			return
		}
		c.Header("X-Content-Type-Options", "nosniff")
		c.Data(http.StatusOK, "image/png", png)
	})
	group.PUT("/admin/resource-submission-qr", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		key, ok := idempotency(c)
		if !ok {
			return
		}
		q, err := url.ParseQuery(c.Request.URL.RawQuery)
		if err != nil || len(q) != 1 || len(q["expected_version"]) != 1 {
			resourceError(c, command.ErrInvalid)
			return
		}
		version, err := resourceplaza.Integer(q.Get("expected_version"), true)
		if err != nil {
			resourceError(c, err)
			return
		}
		mediaType := c.GetHeader("Content-Type")
		if len(c.Request.Header.Values("Content-Type")) != 1 || (mediaType != "image/png" && mediaType != "image/jpeg") {
			resourceHTTPError(c, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE")
			return
		}
		if c.Request.ContentLength > resourceplaza.SubmissionQRMaxBytes {
			resourceHTTPError(c, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE")
			return
		}
		out, err := operator.ReplaceSubmissionQR(c.Request.Context(), token, key, c.GetString("request_id"), version, mediaType, c.Request.Body)
		if err != nil {
			resourceError(c, err)
			return
		}
		adminResult(c, http.StatusOK, out)
	})
}
