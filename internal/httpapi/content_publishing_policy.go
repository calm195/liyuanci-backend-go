package httpapi

import (
	"context"
	"net/http"
	"net/url"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/publishingpolicy"
)

// ContentPublishingPolicyAPI 在领域层复核管理员岗位及配置写入权限。
type ContentPublishingPolicyAPI interface {
	Public(context.Context, string) (publishingpolicy.Snapshot, error)
	Admin(context.Context, string, string) (publishingpolicy.Snapshot, error)
	Save(context.Context, string, string, string, publishingpolicy.SaveInput) (publishingpolicy.Snapshot, error)
}

// RegisterContentPublishingPolicy 注册公开配置及超管配置操作。
func RegisterContentPublishingPolicy(r *gin.Engine, s ContentPublishingPolicyAPI) error {
	if r == nil || s == nil {
		return command.ErrInvalid
	}
	group := r.Group("/api/v1", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		query, err := url.ParseQuery(c.Request.URL.RawQuery)
		if err != nil || (len(query) != 0 && (len(query) != 1 || len(query["version"]) != 1 || query.Get("version") != "2")) {
			returnInvalid(c)
			c.Abort()
		}
	})
	group.GET("/content-publishing-policy", func(c *gin.Context) {
		out, err := s.Public(c.Request.Context(), c.GetString("request_id"))
		publishingPolicyResult(c, out, err)
	})
	group.GET("/admin/content-publishing-policy", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		out, err := s.Admin(c.Request.Context(), token, c.GetString("request_id"))
		publishingPolicyResult(c, out, err)
	})
	group.PUT("/admin/content-publishing-policy", func(c *gin.Context) {
		token, ok := bearer(c)
		if !ok {
			return
		}
		key, ok := idempotency(c)
		if !ok {
			return
		}
		var input publishingpolicy.SaveInput
		if strictJSON(c, &input) != nil || (input.GuideRequiresVerification != nil) != (c.Query("version") == "2") {
			returnInvalid(c)
			return
		}
		out, err := s.Save(c.Request.Context(), token, key, c.GetString("request_id"), input)
		publishingPolicyResult(c, out, err)
	})
	return nil
}

func publishingPolicyResult(c *gin.Context, out publishingpolicy.Snapshot, err error) {
	if err != nil {
		adminError(c, err)
		return
	}
	if c.Query("version") == "2" {
		adminResult(c, http.StatusOK, publishingpolicy.VersionTwo(out))
		return
	}
	adminResult(c, http.StatusOK, out)
}
