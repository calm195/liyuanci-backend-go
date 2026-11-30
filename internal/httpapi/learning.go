package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
)

type learningAPI interface {
	ReadLearning(context.Context, string, string, string, string, resourceplaza.LearningQuery, bool) (any, error)
	WriteLearning(context.Context, string, string, string, string, string, string, resourceplaza.LearningInput) (any, error)
}

// registerLearning 在两个既有资料服务装配中挂载学习目录，协议测试探针无需实现扩展能力。
func registerLearning(r *gin.Engine, student, admin ResourcesAPI) {
	users, ok := student.(learningAPI)
	staff, okStaff := admin.(learningAPI)
	if !ok || !okStaff {
		return
	}
	for _, kind := range []string{"courses", "teachers", "entries"} {
		path := "/api/v1/learning/" + kind
		r.GET(path, learningHandler(users, kind, "list", false))
		r.GET(path+"/:id", learningHandler(users, kind, "detail", false))
	}
	r.PUT("/api/v1/learning/offerings/:id/style-vote", learningHandler(users, "offerings", "vote", false))
	for _, kind := range []string{"colleges", "teachers", "courses", "offerings", "entries"} {
		path := "/api/v1/admin/learning/" + kind
		r.GET(path, learningHandler(staff, kind, "list", true))
		r.GET(path+"/:id", learningHandler(staff, kind, "detail", true))
		r.PUT(path+"/:id", learningHandler(staff, kind, "update", true))
		if kind != "entries" {
			r.POST(path, learningHandler(staff, kind, "create", true))
		}
	}
	for _, action := range []string{"publish", "withdraw"} {
		r.POST("/api/v1/admin/learning/entries/:id/"+action, learningHandler(staff, "entries", action, true))
	}
}

func learningHandler(s learningAPI, kind, action string, admin bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		token, ok := bearer(c)
		if !ok {
			return
		}
		id := c.Param("id")
		var err error
		if id != "" {
			if id, err = resourceplaza.ID(id); err != nil {
				resourceError(c, err)
				return
			}
		}
		var out any
		status := 200
		if c.Request.Method == "GET" {
			q, e := learningQuery(c.Request.URL.RawQuery, kind, action, admin)
			raw, re := io.ReadAll(io.LimitReader(c.Request.Body, 1))
			if e != nil || re != nil || len(raw) > 0 {
				resourceError(c, command.ErrInvalid)
				return
			}
			out, err = s.ReadLearning(c.Request.Context(), token, c.GetString("request_id"), kind, id, q, admin)
		} else {
			if c.Request.URL.RawQuery != "" {
				resourceError(c, command.ErrInvalid)
				return
			}
			in, key, ok := learningBody(c, kind, action)
			if !ok {
				return
			}
			out, err = s.WriteLearning(c.Request.Context(), token, c.GetString("request_id"), key, kind, action, id, in)
			if action == "create" {
				status = 201
			}
		}
		if err != nil {
			var conflict *resourceplaza.DirectoryDisableConflict
			if admin && action == "update" && errors.As(err, &conflict) {
				c.AbortWithStatusJSON(http.StatusConflict, gin.H{
					"code":                http.StatusConflict,
					"message":             "资料请求未完成",
					"error_code":          "STATE_CONFLICT",
					"request_id":          c.GetString("request_id"),
					"blocking_references": conflict,
				})
			} else {
				resourceError(c, err)
			}
			return
		}
		adminResult(c, status, out)
	}
}

func learningQuery(raw, kind, action string, admin bool) (q resourceplaza.LearningQuery, err error) {
	q.Limit = 20
	if admin {
		q.Page = 1
	}
	if len(raw) > 8192 {
		return q, command.ErrInvalid
	}
	values, e := url.ParseQuery(raw)
	if e != nil || action != "list" && len(values) > 0 {
		return q, command.ErrInvalid
	}
	for k, vs := range values {
		if len(vs) != 1 {
			return q, command.ErrInvalid
		}
		val := vs[0]
		switch {
		case k == "q":
			q.Q, e = resourceplaza.Text("q", val)
		case k == "type" && kind == "courses":
			if !slices.Contains([]string{"general_elective", "professional_required", "professional_elective"}, val) {
				return q, command.ErrInvalid
			}
			q.Type = val
		case k == "college_id" && kind == "teachers":
			q.CollegeID, e = resourceplaza.ID(val)
		case k == "teacher_id" && admin && (kind == "courses" || kind == "offerings"):
			q.TeacherID, e = resourceplaza.ID(val)
		case k == "course_id" && admin && kind == "offerings":
			q.CourseID, e = resourceplaza.ID(val)
		case k == "enabled" && admin:
			if val != "true" && val != "false" {
				return q, command.ErrInvalid
			}
			q.Enabled = val
		case k == "cursor" && !admin:
			if val == "" || len(val) > 2048 {
				return q, command.ErrInvalid
			}
			q.Cursor = val
		case k == "page" && admin:
			var n int64
			n, e = resourceplaza.Integer(val, false)
			if n > 1000000 {
				return q, command.ErrInvalid
			}
			q.Page = int(n)
		case k == "limit":
			var n int64
			n, e = resourceplaza.Integer(val, false)
			if n > 100 {
				return q, command.ErrInvalid
			}
			q.Limit = int(n)
		default:
			return q, command.ErrInvalid
		}
		if e != nil {
			return q, e
		}
	}
	return q, nil
}

func learningBody(c *gin.Context, kind, action string) (in resourceplaza.LearningInput, key string, ok bool) {
	if len(c.Request.Header.Values("Content-Type")) != 1 || c.ContentType() != "application/json" {
		resourceHTTPError(c, 415, "UNSUPPORTED_MEDIA_TYPE")
		return
	}
	key = c.GetHeader("Idempotency-Key")
	if len(c.Request.Header.Values("Idempotency-Key")) != 1 || len(key) < 1 || len(key) > 128 || strings.ContainsFunc(key, func(r rune) bool { return r < 33 || r > 126 }) {
		resourceError(c, command.ErrInvalid)
		return
	}
	raw, e := io.ReadAll(io.LimitReader(c.Request.Body, 65537))
	if len(raw) > 65536 {
		resourceHTTPError(c, 413, "PAYLOAD_TOO_LARGE")
		return
	}
	keys := resourceplaza.LearningFields(kind, action)
	fields, match := learningObject(raw, keys, "style", "classroom_weeks", "lab_weeks", "grading", "draft_guide")
	if e != nil || !match || !strictWhisperUnicode(raw) || matchmakingJSONValue(json.NewDecoder(bytes.NewReader(raw))) != nil {
		resourceError(c, command.ErrInvalid)
		return
	}
	if v := fields["grading"]; v != nil && string(v) != "null" {
		if _, valid := learningObject(v, []string{"regular", "exam", "paper", "lab"}); !valid {
			resourceError(c, command.ErrInvalid)
			return
		}
	}
	if v := fields["draft_guide"]; v != nil && string(v) != "null" {
		if _, valid := learningObject(v, []string{"academic_year", "audience", "source", "body", "updated_date", "source_url"}, "source_url"); !valid {
			resourceError(c, command.ErrInvalid)
			return
		}
	}
	if json.Unmarshal(raw, &in) != nil {
		resourceError(c, command.ErrInvalid)
		return
	}
	return in, key, true
}

// learningObject 核对全部必填字段以及允许显式取消或未知值的位置。
func learningObject(raw []byte, keys []string, nullable ...string) (map[string]json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) != len(keys) {
		return nil, false
	}
	for _, key := range keys {
		value, found := fields[key]
		if !found || string(value) == "null" && !slices.Contains(nullable, key) {
			return nil, false
		}
	}
	return fields, true
}
