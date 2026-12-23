package httpapi

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

// 关联页与操作日志分开授权和读取。旧版服务忽略筛选时不得返回未筛选结果。
func registerLinkedWishes(g *gin.RouterGroup, s *wish.Service) {
	const base = "/admin/task-box-events/:id/wishes"
	for suffix, part := range map[string]string{"": "list", "/:wish": "detail", "/:wish/tasks": "tasks", "/:wish/comments": "comments", "/:wish/tasks/:task/replies": "replies"} {
		g.GET(base+suffix, func(c *gin.Context) {
			token, err := whisperBearer(c, true)
			if err != nil {
				adminError(c, err)
				return
			}
			r := wish.LinkedRequest{BoxRequest: boxRequest(c, "history", token), Part: part, WishID: c.Param("wish"), TaskID: c.Param("task")}
			if !parseLinkedQuery(c.Request.URL.RawQuery, &r) {
				adminError(c, command.ErrInvalid)
				return
			}
			data, err := s.LinkedWishes(c.Request.Context(), r)
			if err != nil {
				adminError(c, err)
				return
			}
			adminResult(c, http.StatusOK, data)
		})
	}
}

func parseLinkedQuery(raw string, r *wish.LinkedRequest) bool {
	values, err := url.ParseQuery(raw)
	if err != nil {
		return false
	}
	r.Page, r.Size = 1, 10
	for k, v := range values {
		if len(v) != 1 || r.Part == "detail" {
			return false
		}
		switch k {
		case "page":
			r.Page, err = strconv.Atoi(v[0])
		case "page_size":
			r.Size, err = strconv.Atoi(v[0])
		case "q", "completion":
			if r.Part != "list" {
				return false
			}
			r.Query, r.Completion = values.Get("q"), values.Get("completion")
			if k == "completion" && r.Completion == "" {
				return false
			}
		case "expected_version":
			if r.Part != "replies" {
				return false
			}
			r.ExpectedVersion, err = strconv.ParseInt(v[0], 10, 64)
		default:
			return false
		}
		if err != nil {
			return false
		}
	}
	return r.Part != "replies" || r.ExpectedVersion > 0
}
