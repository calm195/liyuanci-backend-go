package httpapi

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

// RegisterTaskBox 按操作区分读写白名单，所有私有结果禁止缓存。
func RegisterTaskBox(router *gin.Engine, s *wish.Service) {
	g := router.Group("/api/v1")
	g.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		if command.TaskBoxReadsPaused(c.Request.Context()) {
			adminError(c, command.ErrUnavailable)
			c.Abort()
			return
		}
		if !wish.TaskBoxSupported(c.Request.Context()) {
			adminError(c, command.ErrClientUpgradeRequired)
			c.Abort()
			return
		}
		c.Next()
	})
	registerLinkedWishes(g, s)
	for path, op := range map[string]string{
		"/me/task-boxes/home": "home", "/task-box-categories": "categories",
		"/me/task-box-tasks/:id": "private",
		"/admin/task-box-events": "events", "/admin/task-box-events/:id/history": "history",
		"/admin/task-box-reviews": "reviews", "/task-box-events": "public", "/me/task-boxes": "mine",
		"/task-box-events/history": "public_history", "/task-box-events/:id": "public_event",
		"/wishes/:id/task-box-tasks": "thread", "/task-box-feedback-images/:id": "photo",
	} {
		g.GET(path, func(c *gin.Context) {
			if (op == "home" || op == "categories" || op == "private") && !wish.TaskBoxReadV2(c.Request.Context()) {
				adminError(c, command.ErrClientUpgradeRequired)
				return
			}
			if !validTaskBoxQuery(c, op) {
				adminError(c, command.ErrInvalid)
				return
			}
			guest := op == "categories" || op == "public" || op == "public_history" || op == "public_event" || op == "thread" || op == "photo"
			token, err := whisperBearer(c, !guest)
			if err != nil {
				adminError(c, err)
				return
			}
			r := boxRequest(c, op, token)
			r.Page, _ = strconv.Atoi(c.DefaultQuery("page", "1"))
			r.Size, _ = strconv.Atoi(c.DefaultQuery("page_size", "20"))
			r.Query = c.Query("q")
			if op == "categories" {
				r.Size, _ = strconv.Atoi(c.DefaultQuery("limit", "20"))
				r.Cursor = c.Query("cursor")
			}
			r.ListVersion = c.Query("list_version")
			r.Phase = c.Query("phase")
			r.Completion = c.Query("completion")
			r.Status = c.Query("status")
			r.Type = c.Query("type")
			if values, provided := c.GetQueryArray("count_only"); provided {
				if op != "reviews" || len(values) != 1 || values[0] != "1" {
					adminError(c, command.ErrInvalid)
					return
				}
				r.CountOnly = true
			}
			r.Role = c.Query("role")
			r.EventID = c.Query("event_id")
			if op == "photo" {
				r.Query = c.Query("feedback_id")
				r.Status = c.Query("expected_version")
				r.Type = c.Query("variant")
			}
			out, err := s.BoxRead(c.Request.Context(), r)
			if err != nil {
				adminError(c, err)
				return
			}
			if photo, ok := out.(wish.BoxPhoto); ok {
				defer clear(photo.Data)
				c.Header("X-Content-Type-Options", "nosniff")
				c.Data(http.StatusOK, photo.Media, photo.Data)
				return
			}
			adminResult(c, http.StatusOK, out)
		})
	}
	const configuration = "name description starts_at opens_at category tag kinds"
	for _, route := range []struct{ method, path, op, fields string }{
		{"POST", "/admin/task-box-events", "create", configuration},
		{"PUT", "/admin/task-box-events/:id", "update", configuration + " expected_version"},
		{"PUT", "/admin/task-box-events/:id/enabled", "toggle", "expected_version enabled"},
		{"POST", "/admin/task-box-reviews/:id/decision", "decision", "decision expected_version reason"},
		{"POST", "/wishes/:id/task-box-tasks", "task", "body kind identity expected_profile_version expected_post_version expected_task_box_event_version sealed_preview_version"},
		{"PUT", "/me/task-box-tasks/:id", "private_edit", "body expected_revision expected_task_box_event_version"},
		{"POST", "/me/task-box-tasks/:id/resolve", "private_resolve", "key"},
		{"POST", "/me/task-box-receipts/resolve", "resolve", "wish_id key"},
		{"POST", "/task-box-tasks/:id/feedback", "feedback", "body expected_version image_ids"},
		{"POST", "/task-box-tasks/:id/replies", "reply", "body expected_version identity expected_profile_version"},
		{"POST", "/task-box-tasks/:id/withdraw", "withdraw", "expected_version"},
		{"POST", "/task-box-tasks/:id/report", "report", "reason expected_version"},
		{"PUT", "/task-box-tasks/:id", "edit", "body expected_version"},
		{"POST", "/me/task-box-feedback/:id/withdraw", "unfeedback", "expected_version"},
		{"POST", "/task-box-feedback-images", "image", ""},
	} {
		g.Handle(route.method, route.path, func(c *gin.Context) {
			if command.TaskBoxWritesPaused(c.Request.Context(), route.op) {
				adminError(c, command.ErrUnavailable)
				return
			}
			token, ok := bearer(c)
			if !ok {
				return
			}
			r := boxRequest(c, route.op, token)
			if route.op != "resolve" && route.op != "private_resolve" {
				r.Key, ok = idempotency(c)
				if !ok {
					return
				}
			}
			var in wish.BoxInput
			if route.op == "image" {
				if err := boxImageForm(c, &r, &in); err != nil {
					adminError(c, err)
					return
				}
				defer clear(in.Data)
			} else {
				data, fields, err := readWishJSON(c, strings.Fields(route.fields))
				defer clear(data)
				if err != nil || !strictWhisperUnicode(data) || json.Unmarshal(data, &in) != nil {
					returnInvalid(c)
					return
				}
				if fields["sealed_preview_version"] != nil && (in.SealedPreviewVersion == nil || *in.SealedPreviewVersion != 1) {
					returnInvalid(c)
					return
				}
				if in.Identity != nil {
					payload, _ := json.Marshal(map[string]json.RawMessage{"body": fields["body"], "identity": fields["identity"]})
					if _, e := decodeWhisperPost(payload, "create"); e != nil || in.ExpectedProfileVersion < 1 {
						returnInvalid(c)
						return
					}
				} else if fields["expected_profile_version"] != nil {
					returnInvalid(c)
					return
				}
			}
			out, err := s.BoxWrite(c.Request.Context(), r, in)
			if err != nil {
				adminError(c, err)
				return
			}
			status := http.StatusOK
			if route.op == "task" {
				status = http.StatusAccepted
			}
			adminResult(c, status, out)
		})
	}
}

// validTaskBoxQuery 为新版读取逐路由校验参数，防止忽略筛选或接收歧义游标。
func validTaskBoxQuery(c *gin.Context, op string) bool {
	if !wish.TaskBoxReadV2(c.Request.Context()) {
		return !c.Request.URL.Query().Has("list_version")
	}
	var allowed string
	switch op {
	case "categories":
		allowed = " q cursor limit "
	case "thread":
		allowed = " page page_size list_version "
	case "mine":
		allowed = " page page_size event_id role q "
	case "events", "public":
		allowed = " page page_size q phase "
	case "public_history":
		allowed = " page page_size "
	case "reviews":
		allowed = " page page_size type status count_only "
	case "history":
		allowed = " page page_size q completion "
	}
	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		return false
	}
	for k, values := range query {
		if strings.ContainsAny(k, " \n\t") || !strings.Contains(allowed, " "+k+" ") || len(values) != 1 || strings.TrimSpace(values[0]) == "" {
			return false
		}
	}
	return true
}

func boxRequest(c *gin.Context, op, token string) wish.BoxRequest {
	return wish.BoxRequest{Op: op, Token: token, ID: c.Param("id"), RID: c.GetString("request_id"), Path: c.Request.URL.Path, Method: c.Request.Method}
}

func boxImageForm(c *gin.Context, r *wish.BoxRequest, in *wish.BoxInput) error {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, wish.ImageMaxBytes+65536)
	if err := c.Request.ParseMultipartForm(wish.ImageMaxBytes + 65536); err != nil {
		return command.ErrInvalid
	}
	form := c.Request.MultipartForm
	if form == nil || len(form.File) != 1 || len(form.File["file"]) != 1 || len(form.Value) != 2 || len(form.Value["task_id"]) != 1 || len(form.Value["expected_version"]) != 1 {
		return command.ErrInvalid
	}
	defer form.RemoveAll()
	r.ID = form.Value["task_id"][0]
	in.ExpectedVersion, _ = strconv.ParseInt(form.Value["expected_version"][0], 10, 64)
	file := form.File["file"][0]
	stream, err := file.Open()
	if err != nil {
		return command.ErrInvalid
	}
	defer stream.Close()
	in.Data, err = io.ReadAll(io.LimitReader(stream, wish.ImageMaxBytes+1))
	if err != nil || len(in.Data) > wish.ImageMaxBytes {
		return command.ErrInvalid
	}
	in.Media, _, _ = mime.ParseMediaType(file.Header.Get("Content-Type"))
	if in.Media == "" || in.Media == "application/octet-stream" {
		in.Media = http.DetectContentType(in.Data)
	}
	return nil
}
