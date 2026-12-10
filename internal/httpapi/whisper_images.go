package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
)

const whisperImageUploadPath = "/api/v1/me/whispers/images"

// RegisterWhisperImages 注册带授权的上传和精确版本图片读取。
func RegisterWhisperImages(r *gin.Engine, s *whisper.Service, review func(context.Context, string, string, string, string, string) ([]byte, error)) {
	r.POST(whisperImageUploadPath, func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		token, ok := bearer(c)
		if !ok {
			return
		}
		key, ok := idempotency(c)
		if !ok {
			return
		}
		data, media, err := readImageUpload(c, whisper.ImageMaxBytes)
		defer clear(data)
		if err != nil {
			adminError(c, err)
			return
		}
		out, err := s.UploadImage(c.Request.Context(), token, key, c.GetString("request_id"), media, bytes.NewReader(data))
		if err != nil {
			adminError(c, err)
			return
		}
		adminResult(c, http.StatusOK, out)
	})
	registerImageReviewStatus(r, "/api/v1/me/whispers/images/:image_id/status", "image_id", s.ImageReviewStatus)
	for _, route := range []struct {
		path string
		mode string
	}{
		{"/api/v1/me/whispers/images/:image_id", "owner"},
		{"/api/v1/whispers/posts/:post_id/images/:version/:image_id", "public"},
		{"/api/v1/admin/whispers/reviews/:id/images/:image_id", "review"},
	} {
		r.GET(route.path, func(c *gin.Context) {
			c.Header("Cache-Control", "private, no-store")
			c.Header("X-Content-Type-Options", "nosniff")
			token, err := whisperBearer(c, route.mode != "public")
			if err != nil {
				adminError(c, err)
				return
			}
			image, post, task, variant := c.Param("image_id"), c.Param("post_id"), c.Param("id"), c.Query("variant")
			q := c.Request.URL.Query()
			if !whisper.ValidID(image) || len(q["variant"]) > 1 || !slicesWhisper(variant, "", "thumbnail", "preview") {
				adminError(c, command.ErrInvalid)
				return
			}
			for key := range q {
				if key != "variant" && key != "metadata" && key != "preview_revision" {
					adminError(c, command.ErrInvalid)
					return
				}
			}
			if !validatePreviewQuery(c, variant, route.mode != "review") {
				return
			}
			ctx, rid := c.Request.Context(), c.GetString("request_id")
			var data []byte
			if route.mode == "review" {
				if !whisper.ValidID(task) {
					adminError(c, command.ErrInvalid)
					return
				}
				data, err = review(ctx, token, rid, task, image, variant)
			} else {
				var version int64
				if route.mode == "public" {
					version, err = strconv.ParseInt(c.Param("version"), 10, 64)
					if err != nil || version < 1 || !whisper.ValidID(post) {
						adminError(c, command.ErrInvalid)
						return
					}
				}
				if q.Get("metadata") == "1" {
					revision, e := s.PreviewImageRevision(ctx, token, rid, image, post, version)
					replyImageRevision(c, revision, e)
					return
				}
				data, err = s.ReadImage(ctx, token, rid, image, post, version, variant)
			}
			defer clear(data)
			if err != nil {
				adminError(c, err)
				return
			}
			replyImageBytes(c, data)
		})
	}
}
