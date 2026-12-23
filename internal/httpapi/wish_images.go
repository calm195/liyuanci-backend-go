package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// WishImageAPI 以独立授权边界上传与读取心愿图片。
type WishImageAPI interface {
	UploadImage(context.Context, string, string, string, string, io.Reader) (wish.Image, error)
	ReadImageVariant(context.Context, string, string, string, string, string) ([]byte, error)
	ImageReviewStatus(context.Context, string, string, string) (string, error)
}

// WishIdentityCapability 将新客户端能力传入领域投影，旧客户端不获得半匿名作者结构。
func WishIdentityCapability() gin.HandlerFunc {
	return WishIdentityWithTaskBox(command.TaskBoxPauses{})
}

// WishIdentityWithTaskBox 先注入服务端应急开关，再校验客户端协议声明。
func WishIdentityWithTaskBox(pauses command.TaskBoxPauses) gin.HandlerFunc {
	return func(c *gin.Context) {
		versions := c.Request.Header.Values("X-Task-Box-Version")
		read := c.Request.Header.Values("X-Task-Box-Read-Version")
		if len(versions) > 1 || len(versions) == 1 && versions[0] != "1" ||
			len(read) > 1 || len(read) == 1 && (len(versions) != 1 || read[0] != "2" || c.Request.Method != http.MethodGet) {
			adminError(c, command.ErrInvalid)
			c.Abort()
			return
		}
		c.Request = c.Request.WithContext(wish.WithTaskBoxCapability(command.WithTaskBoxPauses(c.Request.Context(), pauses), len(versions) == 1))
		c.Request = c.Request.WithContext(wish.WithIdentityCapability(c.Request.Context(), c.GetHeader("X-Wish-Identity-Version") == "2" || strings.HasPrefix(c.Request.URL.Path, "/api/v1/admin/")))
		if len(read) == 1 && taskBoxReadPath(c.FullPath()) {
			c.Request = c.Request.WithContext(command.WithTaskBoxReadV2(c.Request.Context()))
		}
		c.Next()
	}
}

// taskBoxReadPath 防止无关模块错误确认任务盒能力。
func taskBoxReadPath(path string) bool {
	switch strings.TrimPrefix(path, "/api/v1") {
	case "/wishes", "/wishes/:id", "/me/wishes", "/me/wishes/:id",
		"/task-box-categories", "/task-box-events", "/task-box-events/:id", "/task-box-events/history",
		"/me/task-boxes", "/me/task-boxes/home", "/me/task-box-tasks/:id", "/wishes/:id/task-box-tasks",
		"/admin/task-box-events", "/admin/task-box-events/:id/history", "/admin/task-box-reviews":
		return true
	}
	return strings.HasPrefix(path, "/api/v1/admin/task-box-events/:id/wishes")
}

// RegisterWishImages 注册有界上传及逐次复核可见性的图片读取。
func RegisterWishImages(r *gin.Engine, service WishImageAPI) error {
	if r == nil || service == nil {
		return command.ErrInvalid
	}
	r.POST("/api/v1/wish-images", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		token, ok := bearer(c)
		if !ok {
			return
		}
		key, ok := idempotency(c)
		if !ok {
			return
		}
		data, media, e := readImageUpload(c, wish.ImageMaxBytes)
		defer clear(data)
		if e != nil {
			adminError(c, e)
			return
		}
		out, e := service.UploadImage(c.Request.Context(), token, key, c.GetString("request_id"), media, bytes.NewReader(data))
		if e != nil {
			adminError(c, e)
			return
		}
		adminResult(c, http.StatusOK, out)
	})
	r.GET("/api/v1/wish-images/:id", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		token, ok := optionalStoryToken(c)
		if !ok {
			return
		}
		variant := c.Query("variant")
		if !validatePreviewQuery(c, variant, true) {
			return
		}
		if c.Query("metadata") == "1" {
			reader, ok := service.(interface {
				PreviewImageRevision(context.Context, string, string, string, string) (string, error)
			})
			if !ok {
				adminError(c, command.ErrUnavailable)
				return
			}
			revision, err := reader.PreviewImageRevision(c.Request.Context(), token, c.GetString("request_id"), c.Param("id"), c.Query("wish_id"))
			replyImageRevision(c, revision, err)
			return
		}
		data, e := service.ReadImageVariant(c.Request.Context(), token, c.GetString("request_id"), c.Param("id"), c.Query("wish_id"), variant)
		defer clear(data)
		if e != nil {
			adminError(c, e)
			return
		}
		replyImageBytes(c, data)
	})
	registerImageReviewStatus(r, "/api/v1/wish-images/:id/status", "id", service.ImageReviewStatus)
	return nil
}

func registerImageReviewStatus(r *gin.Engine, path, param string, read func(context.Context, string, string, string) (string, error)) {
	r.GET(path, func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		token, ok := bearer(c)
		if !ok {
			return
		}
		if len(c.Request.URL.Query()) != 0 {
			adminError(c, command.ErrInvalid)
			return
		}
		state, err := read(c.Request.Context(), token, c.GetString("request_id"), c.Param(param))
		if err != nil {
			adminError(c, err)
			return
		}
		adminResult(c, http.StatusOK, gin.H{"scan_state": state})
	})
}

// RegisterAdminWishImages 由应用提供案件授权和图片读取协作，不允许对象ID单独授权。
func RegisterAdminWishImages(r *gin.Engine, read func(context.Context, string, string, string, string, string, string) ([]byte, error)) {
	r.GET("/api/v1/admin/wish-images/:id", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		token, ok := bearer(c)
		if !ok {
			return
		}
		data, e := read(c.Request.Context(), token, c.GetString("request_id"), c.Query("case_id"), c.Query("wish_id"), c.Param("id"), c.Query("variant"))
		defer clear(data)
		if e != nil {
			adminError(c, e)
			return
		}
		c.Data(http.StatusOK, http.DetectContentType(data), data)
	})
}

func readImageUpload(c *gin.Context, maxBytes int64) (_ []byte, _ string, err error) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes+(64<<10))
	reader, e := c.Request.MultipartReader()
	if e != nil {
		return nil, "", command.ErrInvalid
	}
	part, e := reader.NextPart()
	if e != nil || part.FormName() != "file" || part.FileName() == "" {
		return nil, "", command.ErrInvalid
	}
	data, e := io.ReadAll(io.LimitReader(part, maxBytes+1))
	defer func() {
		if err != nil {
			clear(data)
		}
	}()
	var limit *http.MaxBytesError
	if errors.As(e, &limit) || int64(len(data)) > maxBytes {
		return nil, "", imageinput.ErrImageInputTooLarge
	}
	if e != nil {
		return nil, "", command.ErrInvalid
	}
	if len(data) < imageinput.MinUploadBytes {
		return nil, "", imageinput.ErrImageInputTooSmall
	}
	media, parameters, e := mime.ParseMediaType(part.Header.Get("Content-Type"))
	if e != nil || len(parameters) > 0 {
		return nil, "", imageinput.ErrContentImageFormat
	}
	if media == "application/octet-stream" {
		media = http.DetectContentType(data)
	}
	if media != "image/jpeg" && media != "image/png" {
		return nil, "", imageinput.ErrContentImageFormat
	}
	if _, e = reader.NextPart(); !errors.Is(e, io.EOF) {
		return nil, "", command.ErrInvalid
	}
	return data, media, nil
}
