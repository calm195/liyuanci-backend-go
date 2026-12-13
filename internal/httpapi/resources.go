package httpapi

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/url"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
)

// ResourcesAPI 是资料业务的完整读写入口；生产装配注入受限数据库服务。
type ResourcesAPI interface {
	Read(context.Context, string, string, string, string, resourceplaza.Query, bool) (any, error)
	Write(context.Context, string, string, string, string, string, resourceplaza.Input) (any, error)
}

// RegisterResources 显式装配资料业务接口，基础健康模式保持无业务路由。
func RegisterResources(r *gin.Engine, student, admin ResourcesAPI) error {
	if r == nil || student == nil || admin == nil {
		return command.ErrInvalid
	}
	registerResourceFiles(r, admin)
	registerResourceImport(r, admin)
	registerSubmissionQR(r, student, admin)
	registerLearning(r, student, admin)
	// 学生与后台共享固定操作协议，但始终选择各自注入的领域服务重新授权。
	routes := []struct {
		method, path, op string
		admin            bool
	}{

		{"GET", "/resource-categories", "categories", false},
		{"GET", "/resources", "list", false},
		{"GET", "/resources/:id", "detail", false},
		{"GET", "/resources/:id/download-info", "download", false},
		{"PUT", "/resources/:id/feedback", "feedback", false},

		{"GET", "/admin/resources", "list", true},
		{"GET", "/admin/resources/:id", "detail", true},
		{"POST", "/admin/resources", "create", true},
		{"PUT", "/admin/resources/:id/content", "update", true},
		{"POST", "/admin/resources/:id/publish", "publish", true},
		{"POST", "/admin/resources/:id/offline", "offline", true},

		{"GET", "/admin/resource-categories", "categories", true},
		{"GET", "/admin/resource-categories/:id", "category_detail", true},
		{"POST", "/admin/resource-categories", "category_create", true},
		{"PUT", "/admin/resource-categories/:id", "category_update", true},
	}
	for _, rt := range routes {
		r.Handle(rt.method, "/api/v1"+rt.path, func(c *gin.Context) {
			c.Header("Cache-Control", "no-store")
			for _, h := range []string{"Authorization", "Content-Type", "Idempotency-Key"} {
				if len(c.Request.Header.Values(h)) > 1 {
					resourceError(c, command.ErrInvalid)
					return
				}
			}
			token, ok := bearer(c)
			if !ok {
				return
			}
			id := c.Param("id")
			var e error
			if id != "" {
				id, e = resourceplaza.ID(id)
				if e != nil {
					resourceError(c, e)
					return
				}
			}
			q, e := resourceQuery(c.Request.URL.RawQuery, rt.op, rt.admin)
			if e != nil {
				resourceError(c, e)
				return
			}
			service := student
			if rt.admin {
				service = admin
			}
			var out any
			status := 200
			if rt.method == "GET" {
				b, e := io.ReadAll(io.LimitReader(c.Request.Body, 1))
				if e != nil || len(b) != 0 {
					resourceError(c, command.ErrInvalid)
					return
				}
				out, e = service.Read(c.Request.Context(), token, c.GetString("request_id"), rt.op, id, q, rt.admin)
				if e != nil {
					resourceError(c, e)
					return
				}
			} else {
				in, key, ok := resourceWriteInput(c, rt.op)
				if !ok {
					return
				}
				out, e = service.Write(c.Request.Context(), token, c.GetString("request_id"), key, rt.op, id, in)
				if e != nil {
					resourceError(c, e)
					return
				}
				if rt.op == "create" || rt.op == "category_create" {
					status = 201
				}
			}
			adminResult(c, status, out)
		})
	}
	return nil
}

// resourceWriteInput 在 HTTP 边界限制媒体类型、请求大小及幂等键，并按操作严格解析字段。
// 校验失败时直接写入原有协议响应，调用者不得继续进入领域事务。
func resourceWriteInput(c *gin.Context, op string) (resourceplaza.Input, string, bool) {
	media, params, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || media != "application/json" || len(params) > 1 ||
		(len(params) == 1 && strings.ToLower(params["charset"]) != "utf-8") {
		resourceHTTPError(c, 415, "UNSUPPORTED_MEDIA_TYPE")
		return resourceplaza.Input{}, "", false
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 65537))
	if err != nil {
		resourceError(c, command.ErrInvalid)
		return resourceplaza.Input{}, "", false
	}
	if len(raw) > 65536 {
		resourceHTTPError(c, 413, "PAYLOAD_TOO_LARGE")
		return resourceplaza.Input{}, "", false
	}
	key := c.GetHeader("Idempotency-Key")
	if len(c.Request.Header.Values("Idempotency-Key")) != 1 || len(key) < 1 || len(key) > 128 {
		resourceError(c, command.ErrInvalid)
		return resourceplaza.Input{}, "", false
	}
	for _, value := range key {
		if value < 33 || value > 126 {
			resourceError(c, command.ErrInvalid)
			return resourceplaza.Input{}, "", false
		}
	}
	in, err := resourceplaza.ParseInput(op, raw)
	if err != nil {
		resourceError(c, err)
		return resourceplaza.Input{}, "", false
	}
	return in, key, true
}

func resourceQuery(raw, op string, admin bool) (q resourceplaza.Query, err error) {
	values, e := url.ParseQuery(raw)
	if e != nil {
		return q, command.ErrInvalid
	}
	size := 0
	q.Limit = 20
	if op == "categories" {
		q.Limit = 100
	}
	allowed := []string{}
	if op == "list" {
		allowed = []string{"q", "category_id", "cursor", "limit"}
		if admin {
			allowed = append(allowed, "status", "page")
		} else {
			allowed = append(allowed, "entry_id", "course_id", "offering_id", "scope", "kind")
		}
	} else if op == "categories" {
		allowed = []string{"cursor", "limit"}
		if admin {
			allowed = append(allowed, "enabled", "page")
		}
	} else if op == "download" {
		allowed = []string{"expected_version"}
	}
	for k, v := range values {
		if len(v) != 1 || !slices.Contains(allowed, k) {
			return q, command.ErrInvalid
		}
		size += len(k) + len(v[0])
		if size > 8192 {
			return q, command.ErrInvalid
		}
		if v[0] == "" && k != "q" {
			return q, command.ErrInvalid
		}
		switch k {
		case "q":
			q.Q, e = resourceplaza.Text("q", v[0])
			q.Q = resourceplaza.Fold(q.Q)
		case "category_id":
			q.CategoryID, e = resourceplaza.ID(v[0])
		case "entry_id":
			q.EntryID, e = resourceplaza.ID(v[0])
		case "course_id":
			q.CourseID, e = resourceplaza.ID(v[0])
		case "offering_id":
			q.OfferingID, e = resourceplaza.ID(v[0])
		case "scope":
			q.Scope = v[0]
			if q.Scope != "common" {
				e = command.ErrInvalid
			}
		case "kind":
			q.Kind = v[0]
			if !resourceplaza.ValidResourceKind(q.Kind) {
				e = command.ErrInvalid
			}
		case "status":
			if !slices.Contains([]string{"draft", "published", "offline"}, v[0]) {
				e = command.ErrInvalid
			}
			q.Status = v[0]
		case "enabled":
			if v[0] != "true" && v[0] != "false" {
				e = command.ErrInvalid
			}
			q.Enabled = v[0]
		case "cursor":
			if len(v[0]) > 2048 {
				e = command.ErrInvalid
			}
			q.Cursor = v[0]
		case "expected_version":
			q.ExpectedVersion, e = resourceplaza.Integer(v[0], false)
		case "page":
			var n int64
			n, e = resourceplaza.Integer(v[0], false)
			if n > 1000000 {
				e = command.ErrInvalid
			}
			q.Page = int(n)
		case "limit":
			var n int64
			n, e = resourceplaza.Integer(v[0], false)
			max := int64(50)
			if op == "categories" {
				max = 100
			}
			if n > max {
				e = command.ErrInvalid
			}
			q.Limit = int(n)
		}
		if e != nil {
			return q, e
		}
	}
	if (op == "download" && q.ExpectedVersion == 0) || (q.Page > 0 && q.Cursor != "") || (q.Scope == "common" && q.OfferingID != "") {
		return q, command.ErrInvalid
	}
	return
}

func resourceHTTPError(c *gin.Context, status int, code string) {
	c.AbortWithStatusJSON(status, gin.H{"code": status, "message": "资料请求未完成", "error_code": code, "request_id": c.GetString("request_id")})
}

func resourceError(c *gin.Context, e error) {
	status, code := 503, "DEPENDENCY_UNAVAILABLE"
	for _, v := range []struct {
		err    error
		status int
		code   string
	}{
		{command.ErrInvalid, 400, "VALIDATION_FAILED"},
		{resourceplaza.ErrSubmissionQRTooLarge, 413, "PAYLOAD_TOO_LARGE"},
		{command.ErrUnauthenticated, 401, "UNAUTHENTICATED"},
		{command.ErrForbidden, 403, "FORBIDDEN"},
		{command.ErrVerificationRequired, 403, "VERIFICATION_REQUIRED"},
		{command.ErrNotFound, 404, "NOT_FOUND"},
		{command.ErrVersionConflict, 409, "VERSION_CONFLICT"},
		{command.ErrIdempotencyConflict, 409, "IDEMPOTENCY_CONFLICT"},
		{command.ErrConflict, 409, "STATE_CONFLICT"},
		{command.ErrContentViolation, 409, "CONTENT_VIOLATION"},
		{resourceplaza.ErrCategoryInUse, 409, "CATEGORY_IN_USE"},
		{resourceplaza.ErrCategoryName, 409, "CATEGORY_NAME_CONFLICT"},
		{command.ErrInternal, 500, "INTERNAL_ERROR"},
	} {
		if errors.Is(e, v.err) {
			status, code = v.status, v.code
			break
		}
	}
	resourceHTTPError(c, status, code)
}
