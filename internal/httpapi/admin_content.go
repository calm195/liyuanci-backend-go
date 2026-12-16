package httpapi

import (
	"io"
	"net/url"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

// RegisterAdminWishContent 注册心愿筛选、详情和公众号草稿导出。
func RegisterAdminWishContent(r *gin.Engine, review *moderation.Service, wishes *wish.Service) error {
	s, err := moderation.NewAdminWishContent(review, wishes)
	if err != nil {
		return err
	}
	if err = registerAdminContent(r, "/api/v1/admin/content/wishes", s); err != nil {
		return err
	}
	registerStoryReads(r, s)
	return nil
}

// RegisterAdminWhisperContent 注册树洞筛选、评论查询和公众号草稿导出。
func RegisterAdminWhisperContent(r *gin.Engine, review *moderation.Service, whispers *whisper.Service) error {
	s, err := moderation.NewAdminWhisperContent(review, whispers)
	if err != nil {
		return err
	}
	return registerAdminContent(r, "/api/v1/admin/content/whispers", s)
}

func registerAdminContent(r *gin.Engine, path string, service *moderation.AdminContent) error {
	if r == nil {
		return command.ErrInvalid
	}
	group := r.Group(path)
	group.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	})
	group.GET("", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		q, err := parseAdminContentQuery(c.Request.URL.RawQuery)
		if err != nil {
			adminError(c, err)
			return
		}
		out, err := service.List(c.Request.Context(), token, c.GetString("request_id"), q)
		if err != nil {
			adminError(c, err)
			return
		}
		adminResult(c, 200, out)
	})
	group.GET("/:id", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		q, err := url.ParseQuery(c.Request.URL.RawQuery)
		page := 0
		includeStats := false
		if err == nil {
			for key, values := range q {
				if len(values) != 1 {
					err = command.ErrInvalid
					break
				}
				switch key {
				case "comments_page":
					page, err = strconv.Atoi(values[0])
				case "include":
					includeStats = values[0] == "stats"
					if !includeStats {
						err = command.ErrInvalid
					}
				default:
					err = command.ErrInvalid
				}
				if err != nil {
					break
				}
			}
		}
		if err != nil {
			adminError(c, command.ErrInvalid)
			return
		}
		out, err := service.DetailWithStats(c.Request.Context(), token, c.GetString("request_id"), c.Param("id"), page, includeStats)
		if err != nil {
			adminError(c, err)
			return
		}
		adminResult(c, 200, out)
	})
	group.PUT("/:id/visibility", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		key, ok := idempotency(c)
		if !ok {
			return
		}
		var in moderation.VisibilityInput
		if strictJSON(c, &in) != nil || c.Request.URL.RawQuery != "" {
			adminError(c, command.ErrInvalid)
			return
		}
		out, err := service.SetVisibility(c.Request.Context(), token, key, c.GetString("request_id"), c.Param("id"), in)
		if err != nil {
			adminError(c, err)
			return
		}
		adminResult(c, 200, out)
	})
	group.POST("/:id/export", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1))
		if c.Request.URL.RawQuery != "" || err != nil || len(body) != 0 {
			adminError(c, command.ErrInvalid)
			return
		}
		out, err := service.Export(c.Request.Context(), token, c.GetString("request_id"), c.Param("id"))
		if err != nil {
			adminError(c, err)
			return
		}
		adminResult(c, 200, gin.H{"markdown": out})
	})
	return nil
}

func parseAdminContentQuery(raw string) (out moderation.AdminContentQuery, err error) {
	q, err := url.ParseQuery(raw)
	if err != nil {
		return out, command.ErrInvalid
	}
	for key, values := range q {
		if len(values) != 1 {
			return out, command.ErrInvalid
		}
		value := values[0]
		switch key {
		case "include":
			if value != "stats" {
				return out, command.ErrInvalid
			}
			out.IncludeStats = true
		case "keyword":
			out.Keyword = value
		case "visibility":
			out.Visibility = value
		case "state":
			out.State = value
		case "requester":
			out.Requester = value
		case "helper":
			out.Helper = value
		case "cursor":
			out.Cursor = value
		case "page":
			out.Page, err = strconv.Atoi(value)
			if err != nil || out.Page < 1 || out.Page > 1000000 {
				return out, command.ErrInvalid
			}
		case "from":
			out.From, err = time.Parse(time.RFC3339, value)
		case "until":
			out.Until, err = time.Parse(time.RFC3339, value)
		default:
			return out, command.ErrInvalid
		}
		if err != nil {
			return out, command.ErrInvalid
		}
	}
	if out.Page > 0 && out.Cursor != "" {
		return out, command.ErrInvalid
	}
	return out, nil
}

// registerStoryReads 将检索词留在请求体，不接收地址上的正文或身份筛选。
func registerStoryReads(r *gin.Engine, s *moderation.AdminContent) {
	group := r.Group("/api/v1/admin/content/stories")
	group.Use(func(c *gin.Context) { c.Header("Cache-Control", "no-store") })
	group.POST("/search", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		var in moderation.StorySearch
		if c.Request.URL.RawQuery != "" || strictJSON(c, &in) != nil {
			adminError(c, command.ErrInvalid)
			return
		}
		out, err := s.SearchStories(c.Request.Context(), token, c.GetString("request_id"), in)
		if err != nil {
			adminError(c, err)
			return
		}
		adminResult(c, 200, out)
	})
	group.GET("/:id", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		q, err := url.ParseQuery(c.Request.URL.RawQuery)
		value := q.Get("expected_story_version")
		version, parseErr := strconv.ParseInt(value, 10, 64)
		if err != nil || parseErr != nil || len(q) != 1 || len(q["expected_story_version"]) != 1 || version <= 0 || strconv.FormatInt(version, 10) != value {
			adminError(c, command.ErrInvalid)
			return
		}
		out, err := s.ReadStory(c.Request.Context(), token, c.GetString("request_id"), c.Param("id"), version)
		if err != nil {
			adminError(c, err)
			return
		}
		adminResult(c, 200, out)
	})
}
