package app

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
)

// TestPostgresTaskBoxClients 仅三仓联调时执行，使用临时库和真实前端接口模块。
func TestPostgresTaskBoxClients(t *testing.T) {
	// 初次投递仅署名触发微信复核，首次反馈也需人工。改稿、回复与重提反馈走自动审核。
	var manual atomic.Bool
	manual.Store(true)
	f := testBoxWithReview(t, func(text string) bool {
		return manual.Load() && (text == "出题人" || text == "完成了两圈，傍晚的操场特别舒服。")
	})
	server := httptest.NewServer(f.router)
	defer server.Close()
	images := t.TempDir()
	for i := range 3 {
		if err := os.WriteFile(filepath.Join(images, strconv.Itoa(i)+".png"), boxPNG(t, i), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var event string
	run := func(side, op, token, id string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "node", "testdata/box-"+side+"-live.cjs")
		cmd.Env = append(os.Environ(), "BOX_IMAGES="+images, "NODE_NO_WARNINGS=1", "BOX_API="+server.URL+"/api/v1", "BOX_TOKEN="+token, "BOX_OP="+op, "BOX_WISH="+f.wish, "BOX_ID="+id, "BOX_EVENT="+event)
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s %s", side, op, data)
		}
		var out struct{ ID string }
		if json.Unmarshal(data, &out) != nil {
			t.Fatal("客户端返回结果不能解析")
		}
		t.Log(side, op, "正常")
		return out.ID
	}
	event = run("admin", "create", f.admin, "")
	f.wish = run("mini", "publish", f.owner, "")
	f.publish(t)
	task := run("mini", "send", f.student, "")
	other := run("mini", "send", f.student, "")
	if task == other {
		t.Fatal("同文主动投递被合并")
	}
	f.screen(t)
	run("admin", "approve", f.reviewer, task)
	run("mini", "sealed", f.student, task)
	manual.Store(false)
	run("mini", "editSealed", f.student, task)
	f.screen(t)
	run("admin", "hidden", f.admin, event)
	run("admin", "pause", f.admin, event)
	run("mini", "archiveSealed", "", "")
	run("mini", "sealed", f.owner, "")
	f.open(t, event)
	run("mini", "archiveOpened", "", "")
	run("admin", "approve", f.reviewer, other)
	run("mini", "reply", f.student, other)
	f.screen(t)
	manual.Store(true)
	rejected := run("mini", "feedback", f.owner, task)
	f.screen(t)
	run("admin", "reject", f.reviewer, rejected)
	run("mini", "rejected", f.owner, task)
	manual.Store(false)
	run("mini", "feedback", f.owner, task)
	run("mini", "pending", f.student, task)
	f.screen(t)
	run("mini", "completed", f.student, "")
	run("mini", "completed", f.owner, "")
	run("admin", "history", f.admin, event)
	report := run("mini", "report", f.student, task)
	f.screen(t)
	run("admin", "remove", f.reviewer, report)
	run("mini", "removed", f.student, task)
	run("mini", "withdrawReply", f.student, other)
	run("admin", "recheck", f.admin, event)
	run("admin", "reserve", f.admin, "")
	run("admin", "blocked", f.admin, "")
	run("mini", "archiveOpened", "", "")
}
