package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// TestTaskBoxEmergencyRoutes 验证服务端应急开关优先于版本头，普通路由可用，恢复后重新检查身份。
func TestTaskBoxEmergencyRoutes(t *testing.T) {
	read := command.TaskBoxPauses{PauseReads: true}
	write := command.TaskBoxPauses{PauseWrites: true}
	tasks := command.TaskBoxPauses{PauseTasks: true}
	feedback := command.TaskBoxPauses{PauseFeedback: true}
	on := command.TaskBoxPauses{}
	for _, tc := range []struct {
		name, method, path string
		pauses             command.TaskBoxPauses
		header             []string
		want               int
	}{
		{"暂停读取", "GET", "/task-box-events", read, []string{"1"}, 503},
		{"暂停往期列表", "GET", "/task-box-events/history", read, []string{"1"}, 503},
		{"暂停期次直读", "GET", "/task-box-events/id", read, []string{"1"}, 503},
		{"旧版不读往期", "GET", "/task-box-events/history", on, nil, 409},
		{"暂停图片", "GET", "/task-box-feedback-images/image", read, []string{"1"}, 503},
		{"暂停审核读取", "GET", "/admin/task-box-reviews", read, []string{"1"}, 503},
		{"暂停时普通页面照常", "GET", "/ordinary", read, []string{"1"}, 204},
		{"暂停写入仍可见", "GET", "/ordinary", write, []string{"1"}, 200},
		{"仅暂停提醒仍可见", "GET", "/ordinary", command.TaskBoxPauses{PauseNotices: true}, []string{"1"}, 200},
		{"恢复后新版", "GET", "/ordinary", on, []string{"1"}, 200},
		{"恢复后旧版", "GET", "/ordinary", on, nil, 204},
		{"伪造版本", "GET", "/ordinary", on, []string{"2"}, 400},
		{"重复版本", "GET", "/ordinary", on, []string{"1", "1"}, 400},
		{"暂停投递", "POST", "/wishes/id/task-box-tasks", tasks, []string{"1"}, 503},
		{"暂停改稿", "PUT", "/task-box-tasks/id", tasks, []string{"1"}, 503},
		{"仅停投递仍校验反馈身份", "POST", "/task-box-tasks/id/feedback", tasks, []string{"1"}, 401},
		{"暂停反馈", "POST", "/task-box-tasks/id/feedback", feedback, []string{"1"}, 503},
		{"暂停上传", "POST", "/task-box-feedback-images", feedback, []string{"1"}, 503},
		{"暂停回复", "POST", "/task-box-tasks/id/replies", write, []string{"1"}, 503},
		{"保留原键核实", "POST", "/me/task-box-receipts/resolve", write, []string{"1"}, 401},
		{"保留主动撤回", "POST", "/task-box-tasks/id/withdraw", write, []string{"1"}, 401},
		{"恢复后重验身份", "POST", "/wishes/id/task-box-tasks", on, []string{"1"}, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := gin.New()
			router.Use(WishIdentityWithTaskBox(tc.pauses))
			RegisterTaskBox(router, nil)
			router.GET("/api/v1/ordinary", func(c *gin.Context) {
				if command.TaskBoxSupported(c.Request.Context()) {
					c.Status(http.StatusOK)
					return
				}
				c.Status(http.StatusNoContent)
			})
			req := httptest.NewRequest(tc.method, "/api/v1"+tc.path, nil)
			for _, v := range tc.header {
				req.Header.Add("X-Task-Box-Version", v)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("状态码 %d，预期 %d", w.Code, tc.want)
			}
		})
	}
}
