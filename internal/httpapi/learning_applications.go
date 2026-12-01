package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
)

type applicationAPI interface {
	ReadApplications(context.Context, string, string, string, string, resourceplaza.ApplicationQuery, bool) (any, error)
	SubmitApplication(context.Context, string, string, string, resourceplaza.ApplicationInput) (any, error)
	DecideApplication(context.Context, string, string, string, string, resourceplaza.ApplicationDecision) (any, error)
}

func registerLearningApplications(r *gin.Engine, student, admin ResourcesAPI) {
	users, ok := student.(applicationAPI)
	staff, okStaff := admin.(applicationAPI)
	if !ok || !okStaff {
		return
	}
	r.GET("/api/v1/learning/offering-context", applicationHandler(users, "context", false))
	r.POST("/api/v1/learning/applications", applicationHandler(users, "submit", false))
	r.GET("/api/v1/learning/me/applications", applicationHandler(users, "list", false))
	r.GET("/api/v1/learning/me/applications/:id", applicationHandler(users, "detail", false))
	r.GET("/api/v1/admin/learning/applications", applicationHandler(staff, "list", true))
	r.GET("/api/v1/admin/learning/applications/:id", applicationHandler(staff, "detail", true))
	r.POST("/api/v1/admin/learning/applications/:id/decision", applicationHandler(staff, "decision", true))
}

func applicationHandler(s applicationAPI, op string, admin bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !selectLearningVersion(c) {
			return
		}
		tok, ok := bearer(c)
		if !ok {
			return
		}
		id := c.Param("id")
		if id != "" {
			var err error
			id, err = resourceplaza.ID(id)
			if err != nil {
				resourceError(c, err)
				return
			}
		}
		ctx, rid := c.Request.Context(), c.GetString("request_id")
		var out any
		var err error
		status := 200
		if c.Request.Method == "GET" {
			q, e := learningApplicationQuery(c.Request.URL.RawQuery, op, admin, resourceplaza.LearningCreditsEnabled(ctx))
			raw, re := io.ReadAll(io.LimitReader(c.Request.Body, 1))
			if e != nil || re != nil || len(raw) > 0 {
				resourceError(c, command.ErrInvalid)
				return
			}
			out, err = s.ReadApplications(ctx, tok, rid, op, id, q, admin)
		} else {
			if c.Request.URL.RawQuery != "" {
				resourceError(c, command.ErrInvalid)
				return
			}
			body, key, ok := learningJSONBody(c)
			if !ok {
				return
			}
			if op == "submit" {
				var in resourceplaza.ApplicationInput
				in, err = resourceplaza.ParseApplication(body, resourceplaza.LearningCreditsEnabled(ctx))
				if err == nil {
					out, err = s.SubmitApplication(ctx, tok, rid, key, in)
					status = 201
				}
			} else {
				var in resourceplaza.ApplicationDecision
				in, err = resourceplaza.ParseApplicationDecision(body, resourceplaza.LearningCreditsEnabled(ctx))
				if err == nil {
					out, err = s.DecideApplication(ctx, tok, rid, key, id, in)
				}
			}
		}
		if err != nil {
			var detail *resourceplaza.ApplicationConflict
			if errors.As(err, &detail) {
				code := "STATE_CONFLICT"
				if errors.Is(err, command.ErrVersionConflict) {
					code = "VERSION_CONFLICT"
				}
				c.AbortWithStatusJSON(409, gin.H{"code": 409, "message": "申请状态已变化", "error_code": code, "details": detail, "request_id": rid})
				return
			}
			resourceError(c, err)
			return
		}
		adminResult(c, status, out)
	}
}

func learningApplicationQuery(raw, op string, admin bool, creditsEnabled bool) (q resourceplaza.ApplicationQuery, err error) {
	if len(raw) > 8192 {
		return q, command.ErrInvalid
	}
	vals, e := url.ParseQuery(raw)
	if e != nil {
		return q, command.ErrInvalid
	}
	q.Limit = 20
	if admin {
		q.Page = 1
		q.Status = "pending"
	}
	for k, vs := range vals {
		if len(vs) != 1 {
			return q, command.ErrInvalid
		}
		v := vs[0]
		switch {
		case op == "context" && k == "offering_id" && creditsEnabled:
			q.OfferingID, e = resourceplaza.ID(v)
		case op == "context" && k == "teacher_id":
			q.TeacherID, e = resourceplaza.ID(v)
		case op == "context" && k == "course_id":
			q.CourseID, e = resourceplaza.ID(v)
		case op == "list" && k == "status" && slices.Contains([]string{"all", "pending", "approved", "rejected"}, v):
			q.Status = v
		case op == "list" && k == "type" && (slices.Contains([]string{"teacher", "course", "offering"}, v) || creditsEnabled && v == "course_credit"):
			q.Type = v
		case op == "list" && admin && k == "q":
			q.Q, e = resourceplaza.Text("q", v)
		case op == "list" && !admin && k == "cursor" && v != "" && len(v) <= 2048:
			q.Cursor = v
		case op == "list" && (k == "limit" || admin && k == "page"):
			n, se := resourceplaza.Integer(v, false)
			if se != nil || n > 1000000 || k == "limit" && n > 100 {
				return q, command.ErrInvalid
			}
			if k == "page" {
				q.Page = int(n)
			} else {
				q.Limit = int(n)
			}
		default:
			return q, command.ErrInvalid
		}
		if e != nil {
			return q, e
		}
	}
	if op == "context" && (q.OfferingID == "" && (q.TeacherID == "" || q.CourseID == "") || q.OfferingID != "" && (q.TeacherID != "" || q.CourseID != "")) {
		return q, command.ErrInvalid
	}
	return q, nil
}

// learningJSONBody 共用目录写接口的大小、幂等键及 JSON 严格校验。
func learningJSONBody(c *gin.Context) ([]byte, string, bool) {
	if len(c.Request.Header.Values("Content-Type")) != 1 || c.ContentType() != "application/json" {
		resourceHTTPError(c, 415, "UNSUPPORTED_MEDIA_TYPE")
		return nil, "", false
	}
	key := c.GetHeader("Idempotency-Key")
	if len(c.Request.Header.Values("Idempotency-Key")) != 1 || len(key) < 1 || len(key) > 128 || strings.ContainsFunc(key, func(r rune) bool { return r < 33 || r > 126 }) {
		resourceError(c, command.ErrInvalid)
		return nil, "", false
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 65537))
	if len(raw) > 65536 {
		resourceHTTPError(c, 413, "PAYLOAD_TOO_LARGE")
		return nil, "", false
	}
	if err != nil || !strictWhisperUnicode(raw) || matchmakingJSONValue(json.NewDecoder(bytes.NewReader(raw))) != nil {
		resourceError(c, command.ErrInvalid)
		return nil, "", false
	}
	return raw, key, true
}
