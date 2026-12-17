package httpapi

import (
	"context"
	"io"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
)

type learningCommentAPI interface {
	ReadComments(context.Context, string, string, string, resourceplaza.Query) (any, error)
	SubmitComment(context.Context, string, string, string, string, resourceplaza.CommentInput) (any, error)
	WithdrawComment(context.Context, string, string, string, string, resourceplaza.CommentInput) (any, error)
	ReadCommentCases(context.Context, string, string, string, resourceplaza.Query, bool) (any, error)
	DecideCommentCase(context.Context, string, string, string, string, resourceplaza.CommentDecision, bool) (any, error)
}

func registerLearningComments(r *gin.Engine, student, admin ResourcesAPI) {
	users, ok := student.(learningCommentAPI)
	staff, okStaff := admin.(learningCommentAPI)
	if !ok || !okStaff {
		return
	}
	studentService, studentsOK := student.(*resourceplaza.Service)
	adminService, adminOK := admin.(*resourceplaza.Service)
	if studentsOK && adminOK {
		course := studentService.CourseComments()
		review := adminService.CourseComments()
		r.GET("/api/v1/learning/courses/:id/comments", learningCommentHandler(course, "feed"))
		r.POST("/api/v1/learning/courses/:id/comments", learningCommentHandler(course, "submit"))
		r.POST("/api/v1/me/course-comments/:id/withdraw", learningCommentHandler(course, "withdraw"))
		for _, queue := range []struct{ path, kind string }{{"course-comments", "review"}, {"course-comment-reports", "report"}} {
			path := "/api/v1/admin/learning/" + queue.path
			r.GET(path, learningCommentHandler(review, queue.kind+"_list"))
			r.GET(path+"/:id", learningCommentHandler(review, queue.kind+"_detail"))
			r.POST(path+"/:id/decision", learningCommentHandler(review, queue.kind+"_decide"))
		}
	}
	r.GET("/api/v1/learning/offerings/:id/comments", learningCommentHandler(users, "feed"))
	r.POST("/api/v1/learning/offerings/:id/comments", learningCommentHandler(users, "submit"))
	r.POST("/api/v1/me/learning-comments/:id/withdraw", learningCommentHandler(users, "withdraw"))
	for _, route := range []struct{ path, list, detail, decide string }{
		{"/api/v1/admin/learning/comments", "review_list", "review_detail", "review_decide"},
		{"/api/v1/admin/learning/comment-reports", "report_list", "report_detail", "report_decide"},
	} {
		r.GET(route.path, learningCommentHandler(staff, route.list))
		r.GET(route.path+"/:id", learningCommentHandler(staff, route.detail))
		r.POST(route.path+"/:id/decision", learningCommentHandler(staff, route.decide))
	}
}

func learningCommentHandler(s learningCommentAPI, op string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		token, ok := bearer(c)
		if !ok {
			return
		}
		id := c.Param("id")
		var err error
		if id != "" {
			id, err = resourceplaza.ID(id)
			if err != nil {
				resourceError(c, err)
				return
			}
		}
		ctx, rid := c.Request.Context(), c.GetString("request_id")
		var out any
		status := 200
		if c.Request.Method == "GET" {
			q, e := commentQuery(c.Request.URL.RawQuery, op)
			if search := c.Request.Header.Values("X-Learning-Comment-Search"); len(search) > 0 {
				word, decode := url.PathUnescape(search[0])
				q.Q = strings.TrimSpace(word)
				if len(search) != 1 || (op != "review_list" && op != "report_list") || decode != nil || !utf8.ValidString(word) || strings.IndexFunc(word, unicode.IsControl) >= 0 || q.Q == "" || utf8.RuneCountInString(q.Q) > 50 {
					e = command.ErrInvalid
				}
			}
			if q.Scope != "" && c.FullPath() != "/api/v1/admin/learning/course-comments" && c.FullPath() != "/api/v1/admin/learning/course-comment-reports" {
				e = command.ErrInvalid
			}
			bytes, readErr := io.ReadAll(io.LimitReader(c.Request.Body, 1))
			if e != nil || readErr != nil || len(bytes) > 0 {
				resourceError(c, command.ErrInvalid)
				return
			}
			if op == "feed" {
				out, err = s.ReadComments(ctx, token, rid, id, q)
			} else {
				out, err = s.ReadCommentCases(ctx, token, rid, id, q, op == "report_list" || op == "report_detail")
			}
		} else {
			if c.Request.URL.RawQuery != "" {
				resourceError(c, command.ErrInvalid)
				return
			}
			raw, key, allowed := learningJSONBody(c)
			if !allowed {
				return
			}
			switch op {
			case "submit", "withdraw":
				var in resourceplaza.CommentInput
				fields := []string{"body", "previous_comment_id"}
				if op == "withdraw" {
					fields = []string{"expected_version"}
				}
				if moderationJSONBody(c, raw, &in, fields...) != nil {
					err = command.ErrInvalid
				} else if op == "submit" {
					out, err = s.SubmitComment(ctx, token, rid, key, id, in)
					status = 201
				} else {
					out, err = s.WithdrawComment(ctx, token, rid, key, id, in)
				}
			case "review_decide", "report_decide":
				var in resourceplaza.CommentDecision
				fields := []string{"decision", "reason", "expected_version"}
				if op == "report_decide" {
					fields = append(fields, "content_version")
				}
				if moderationJSONBody(c, raw, &in, fields...) != nil {
					err = command.ErrInvalid
				} else {
					out, err = s.DecideCommentCase(ctx, token, rid, key, id, in, op == "report_decide")
				}
			default:
				err = command.ErrInvalid
			}
		}
		if err != nil {
			resourceError(c, err)
			return
		}
		adminResult(c, status, out)
	}
}

func commentQuery(raw, op string) (resourceplaza.Query, error) {
	q := resourceplaza.Query{Page: 1, Limit: 20}
	if len(raw) > 8192 {
		return q, command.ErrInvalid
	}
	values, e := url.ParseQuery(raw)
	if e != nil {
		return q, command.ErrInvalid
	}
	feed, review, reports := op == "feed", op == "review_list", op == "report_list"
	for k, fields := range values {
		if len(fields) != 1 {
			return q, command.ErrInvalid
		}
		v := fields[0]
		switch {
		case k == "source" && (review || reports) && slices.Contains([]string{"course", "offering", "all"}, v):
			q.Scope = v
		case feed && k == "cursor" && v != "" && len(v) <= 2048:
			q.Cursor = v
		case review && k == "status" && slices.Contains([]string{"all", "pending"}, v),
			reports && k == "status" && slices.Contains([]string{"all", "open"}, v):
			q.Status = v
		case k == "limit" && (feed || review || reports), k == "page" && (review || reports):
			n, err := resourceplaza.Integer(v, false)
			if err != nil || n > 1000000 || k == "limit" && n > 100 {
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
	}
	return q, nil
}
