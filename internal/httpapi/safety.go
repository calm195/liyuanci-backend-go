package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/safety"
)

// SafetyAPI 提供固定安全治理命令及当前主体可见投影。
type SafetyAPI interface {
	Execute(context.Context, string, string, string, string, string, safety.Input) (any, error)
	List(context.Context, string, string, string, safety.Query) (safety.Page, error)
	Detail(context.Context, string, string, string, string) (any, error)
}

// RegisterSafety 显式装配学生与后台独立服务，基础健康模式不注册这些业务端点。
func RegisterSafety(r *gin.Engine, student, admin SafetyAPI) error {
	if r == nil || student == nil || admin == nil {
		return command.ErrInvalid
	}
	if users, ok := admin.(AdminUsersAPI); ok {
		if err := RegisterAdminUsers(r, users); err != nil {
			return err
		}
	}
	if controls, ok := admin.(UserRestrictionsAPI); ok {
		registerUserRestrictions(r, controls)
	}
	g := r.Group("/api/v1")
	g.Use(func(c *gin.Context) {

		c.Header("Cache-Control", "no-store")
		c.Header("Pragma", "no-cache")
		c.Next()
	})
	// 路由表同时声明领域操作、字段白名单、响应状态和后台边界，避免注册时分散这些协议。
	writes := []struct {
		op, method, path   string
		required, optional []string
		status             int
		admin              bool
	}{
		{"block", "POST", "/me/blocks", []string{"target_user_id"}, nil, 200, false},
		{"unblock", "DELETE", "/me/blocks/:id", []string{"expected_version"}, nil, 204, false},
		{
			"report",
			"POST",
			"/reports",
			[]string{"target_kind", "id", "type_code"},
			[]string{"description", "reason_scope"},
			202,
			false,
		},
		{"appeal", "POST", "/me/appeals", []string{"penalty_id", "body"}, nil, 202, false},
		{"display", "POST", "/me/warnings/:id/display", []string{"expected_version"}, nil, 200, false},
		{"ack", "POST", "/me/warnings/:id/ack", []string{"expected_version"}, nil, 200, false},
		{
			"exception_exit",
			"POST",
			"/wishes/:id/exception-exit",
			[]string{"expected_version"},
			nil,
			200,
			false,
		},
		{
			"report_decision",
			"POST",
			"/admin/reports/:id/decision",
			[]string{"decision", "reason", "expected_version"},
			nil,
			200,
			true,
		},
		{
			"offline",
			"POST",
			"/admin/contents/:kind/:id/offline",
			[]string{"reason", "expected_version"},
			[]string{"report_id", "report_version"},
			200,
			true,
		},
		{
			"release",
			"POST",
			"/admin/contents/:kind/:id/release-restriction",
			[]string{"reason", "expected_version"},
			[]string{"report_id", "report_version"},
			200,
			true,
		},
		{
			"user_ban",
			"POST",
			"/admin/users/:id/restrictions/ban",
			[]string{"reason", "expected_version"},
			nil,
			200,
			true,
		},
		{
			"user_unban",
			"POST",
			"/admin/users/:id/restrictions/unban",
			[]string{"reason", "expected_version"},
			nil,
			200,
			true,
		},
		{
			"user_mute",
			"POST",
			"/admin/users/:id/restrictions/mute",
			[]string{"reason", "expected_version"},
			nil,
			200,
			true,
		},
		{
			"user_unmute",
			"POST",
			"/admin/users/:id/restrictions/unmute",
			[]string{"reason", "expected_version"},
			nil,
			200,
			true,
		},
		{
			"penalty",
			"POST",
			"/admin/users/:id/penalties",
			[]string{"violation_ref", "content_ref", "content_version", "level", "reason", "expected_version"},
			nil,
			200,
			true,
		},
		{
			"appeal_decision",
			"POST",
			"/admin/appeals/:id/decision",
			[]string{"decision", "reason", "expected_version"},
			nil,
			200,
			true,
		},
	}
	for _, route := range writes {
		g.Handle(route.method, route.path, func(c *gin.Context) {
			if strings.HasPrefix(route.op, "user_") && c.Request.URL.RawQuery != "" {
				returnInvalid(c)
				return
			}
			token, ok := bearer(c)
			if !ok {
				return
			}
			if route.op == "block" || route.op == "unblock" {
				if guard, ok := student.(interface {
					LegacyBlocks(context.Context, string) error
				}); ok {
					if e := guard.LegacyBlocks(c.Request.Context(), token); e != nil {
						adminError(c, e)
						return
					}
				}
			}
			key, ok := idempotency(c)
			if !ok {
				return
			}
			allowed := append(append([]string(nil), route.required...), route.optional...)
			data, fields, e := readWishJSON(c, allowed)
			if e != nil {
				adminError(c, e)
				return
			}
			defer clear(data)
			for _, name := range route.required {
				if fields[name] == nil {
					returnInvalid(c)
					return
				}
			}
			var in safety.Input
			if json.Unmarshal(data, &in) != nil {
				returnInvalid(c)
				return
			}
			if route.op == "offline" || route.op == "release" {
				if (fields["report_id"] != nil || fields["report_version"] != nil) && (in.ReportID == "" || in.ReportVersion < 1) {
					returnInvalid(c)
					return
				}
				in.TargetKind = c.Param("kind")
			}
			service := student
			if route.admin {
				service = admin
			}
			out, e := service.Execute(c.Request.Context(), token, key, c.GetString("request_id"), route.op, c.Param("id"), in)
			if e != nil {
				adminError(c, e)
				return
			}
			if route.status == 204 {
				c.Status(http.StatusNoContent)
				return
			}
			adminResult(c, route.status, out)
		})
	}
	for _, route := range []struct {
		op, path string
		admin    bool
	}{

		{"blocks", "/me/blocks", false},
		{"warnings", "/me/warnings", false},
		{"appeals", "/me/appeals", false},
		{"report_types", "/report-types", false},
		{"reports", "/admin/reports", true},
		{"admin_appeals", "/admin/appeals", true},
	} {
		g.GET(route.path, func(c *gin.Context) {
			token, ok := bearer(c)
			if !ok {
				return
			}
			if route.op == "blocks" {
				if guard, ok := student.(interface {
					LegacyBlocks(context.Context, string) error
				}); ok {
					if e := guard.LegacyBlocks(c.Request.Context(), token); e != nil {
						adminError(c, e)
						return
					}
				}
			}
			var query safety.Query
			var e error
			service := student
			if route.admin {
				service = admin
				query.Cursor, query.Limit, query.Page, query.ResolvedOnly, e =
					adminPageQuery(c.Request.URL.RawQuery, 50, route.op == "reports")
			} else {
				var allowed []string
				if route.op == "report_types" {
					allowed = []string{"target_kind"}
					query.TargetKind = c.Query("target_kind")
				}
				old, failure := chatQuery(c, false, allowed...)
				e = failure
				query.Cursor, query.Limit = old.Cursor, old.Limit
			}
			if e != nil {
				adminError(c, e)
				return
			}
			out, e := service.List(
				c.Request.Context(),
				token,
				c.GetString("request_id"),
				route.op,
				query,
			)
			if e != nil {
				adminError(c, e)
				return
			}
			adminResult(c, 200, out)
		})
	}
	for _, route := range []struct{ op, path string }{
		{"report_detail", "/admin/reports/:id"},
		{"report_content_control", "/admin/reports/:id/content-control"},
		{"appeal_detail", "/admin/appeals/:id"},
	} {
		g.GET(route.path, func(c *gin.Context) {
			token, ok := bearer(c)
			if !ok {
				return
			}
			if len(c.Request.URL.Query()) != 0 {
				returnInvalid(c)
				return
			}
			out, e := admin.Detail(c.Request.Context(), token, c.GetString("request_id"), route.op, c.Param("id"))
			if e != nil {
				adminError(c, e)
				return
			}
			adminResult(c, 200, out)
		})
	}
	return nil
}
