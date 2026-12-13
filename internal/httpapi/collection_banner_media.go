package httpapi

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/collectionevent"
)

func registerPublicBannerMedia(g *gin.RouterGroup, service *collectionevent.Service) {
	g.GET("/home/banner-assets/:id", func(c *gin.Context) {
		if !feedbackDetailQuery(c) {
			return
		}
		image, err := service.PublicAssetImage(c.Request.Context(), c.Param("id"))
		bannerImageResult(c, image, err)
	})
	g.GET("/home/hero", func(c *gin.Context) {
		if !feedbackDetailQuery(c) {
			return
		}
		out, err := service.HomeHero(c.Request.Context(), "", false)
		feedbackResult(c, http.StatusOK, out, err)
	})
}

func registerAdminBannerMedia(g *gin.RouterGroup, service *collectionevent.Service) {
	g.GET("/home/banner-assets", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		view, keyword, next, limit, err := bannerAssetQuery(c.Request.URL.RawQuery)
		if err != nil {
			adminError(c, err)
			return
		}
		if view == "library" {
			out, err := service.AssetLibrary(c.Request.Context(), token, keyword, next, limit)
			feedbackResult(c, http.StatusOK, out, err)
		} else {
			out, err := service.AdminAssets(c.Request.Context(), token)
			feedbackResult(c, http.StatusOK, out, err)
		}
	})
	g.GET("/home/banner-assets/:id", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok || !feedbackDetailQuery(c) {
			return
		}
		out, err := service.AssetDetails(c.Request.Context(), token, c.Param("id"))
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/home/banner-asset-images/:id", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok || !feedbackDetailQuery(c) {
			return
		}
		image, err := service.AdminAssetImage(c.Request.Context(), token, c.Param("id"))
		bannerImageResult(c, image, err)
	})
	g.POST("/home/banner-assets", uploadBannerImage(service, false))
	g.POST("/home/banner-assets/:id/versions", uploadBannerImage(service, true))
	g.PATCH("/home/banner-assets/:id", func(c *gin.Context) {
		token, key, in, ok := eventCommandInput[collectionevent.AssetRename](c)
		if !ok {
			return
		}
		out, err := service.RenameAsset(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), in)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.DELETE("/home/banner-assets/:id", func(c *gin.Context) {
		token, key, in, ok := eventCommandInput[collectionevent.DeleteInput](c)
		if !ok {
			return
		}
		out, err := service.DeleteAsset(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), in)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.GET("/home/hero", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok || !feedbackDetailQuery(c) {
			return
		}
		out, err := service.HomeHero(c.Request.Context(), token, true)
		feedbackResult(c, http.StatusOK, out, err)
	})
	g.PUT("/home/hero", func(c *gin.Context) {
		token, key, in, ok := eventCommandInput[collectionevent.HeroInput](c)
		if !ok {
			return
		}
		out, err := service.SaveHero(c.Request.Context(), token, key, c.GetString("request_id"), in)
		feedbackResult(c, http.StatusOK, out, err)
	})
}

func uploadBannerImage(service *collectionevent.Service, replacement bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok || !feedbackDetailQuery(c) {
			return
		}
		key, ok := idempotency(c)
		if !ok {
			return
		}
		if err := service.AuthorizeBannerUpload(c.Request.Context(), token); err != nil {
			adminError(c, err)
			return
		}
		field, limit := "title", int64(480)
		if replacement {
			field, limit = "expected_version", 20
		}
		fieldValue, media, data, err := readImageMultipart(c, field, limit, collectionevent.AssetMaxBytes)
		defer clear(data)
		if err != nil {
			adminError(c, err)
			return
		}
		in := collectionevent.AssetRename{Title: fieldValue}
		if replacement {
			in.Title = ""
			in.ExpectedVersion, err = strconv.ParseInt(fieldValue, 10, 64)
			if err != nil || in.ExpectedVersion < 1 {
				adminError(c, command.ErrInvalid)
				return
			}
		}
		out, err := service.UploadAsset(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), media, data, in)
		feedbackResult(c, http.StatusCreated, out, err)
	}
}

func bannerImageResult(c *gin.Context, image collectionevent.Image, err error) {
	if err != nil {
		adminError(c, err)
		return
	}
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, image.MIME, image.Data)
}

func bannerAssetQuery(raw string) (view, keyword, next string, limit int, err error) {
	limit = 20
	q, err := url.ParseQuery(raw)
	if err != nil {
		return "", "", "", 0, command.ErrInvalid
	}
	for key, values := range q {
		if len(values) != 1 {
			return "", "", "", 0, command.ErrInvalid
		}
		value := values[0]
		switch key {
		case "view":
			if value != "library" {
				return "", "", "", 0, command.ErrInvalid
			}
			view = value
		case "keyword":
			keyword = value
		case "cursor":
			next = value
		case "limit":
			limit, err = strconv.Atoi(value)
			if err != nil || limit < 1 || limit > 50 {
				return "", "", "", 0, command.ErrInvalid
			}
		default:
			return "", "", "", 0, command.ErrInvalid
		}
	}
	if view == "" && (keyword != "" || next != "") {
		return "", "", "", 0, command.ErrInvalid
	}
	return
}
