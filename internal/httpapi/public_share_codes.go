package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

func posterRequest(c *gin.Context, kind string) (context.Context, string, bool) {
	c.Header("Cache-Control", "no-store")
	ctx := c.Request.Context()
	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	env := query.Get("env_version")
	if err != nil || len(query) != 1 || len(query["env_version"]) != 1 || (env != "develop" && env != "trial" && env != "release") {
		returnInvalid(c)
		return ctx, "", false
	}
	h := c.Request.Header
	rev, version := h.Values("X-Share-Config-Revision"), h.Values("X-Share-Content-Version")
	if len(rev) == 0 && len(version) == 0 && (kind == "whisper" || kind == "link") {
		return ctx, env, true
	}
	parse := func(values []string) (int64, bool) {
		if len(values) != 1 {
			return 0, false
		}
		v, err := strconv.ParseInt(values[0], 10, 64)
		return v, err == nil && v >= 0 && strconv.FormatInt(v, 10) == values[0]
	}
	config, ok := parse(rev)
	content, valid := parse(version)
	if kind == "brand" {
		valid = len(version) == 0
	} else {
		valid = valid && content > 0
	}
	if !ok || !valid {
		returnInvalid(c)
		return ctx, "", false
	}
	return command.WithPosterVersion(ctx, command.PosterVersion{Revision: config, Content: content}), env, true
}

// RegisterPublicShareCodes 注册仅使用固定目标页的品牌和公开攻略取码入口。
func RegisterPublicShareCodes(router *gin.Engine, s *wish.Service, guides bool) {
	for route, kind := range map[string]string{"/api/v1/brand/share-code": "brand", "/api/v1/guides/:id/share-code": "guide"} {
		if kind == "guide" && !guides {
			continue
		}
		router.GET(route, func(c *gin.Context) {
			ctx, env, ok := posterRequest(c, kind)
			if !ok {
				return
			}
			token, ok := optionalStoryToken(c)
			if !ok {
				return
			}
			out, err := s.PublicShareCode(ctx, token, c.GetString("request_id"), kind, c.Param("id"), env)
			if err != nil {
				adminError(c, err)
				return
			}
			adminResult(c, http.StatusOK, out)
		})
	}
}
