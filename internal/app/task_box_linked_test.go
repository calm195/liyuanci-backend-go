package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestPostgresBoxOwnerHistory 通过同一套服务复核多端建稿、运营恢复冲突和历史岗授权。
func TestPostgresBoxOwnerHistory(t *testing.T) {
	f := testBox(t)
	check := func(rec *httptest.ResponseRecorder, want int) map[string]any {
		t.Helper()
		if rec.Code != want {
			t.Fatalf("HTTP %d 期望 %d", rec.Code, want)
		}
		if rec.Code == 204 {
			return nil
		}
		var v struct{ Data map[string]any }
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v.Data
	}
	read := func(token, path string, status int) map[string]any {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/"+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Task-Box-Version", "1")
		req.Header.Set("X-Task-Box-Read-Version", "2")
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		if status == 200 && rec.Header().Get("X-Task-Box-Read-Version") != "2" {
			t.Fatal("没有版本回显")
		}
		return check(rec, status)
	}
	now := time.Now().UTC()
	cfg := fmt.Sprintf(`{"name":"日常","description":"测试","category":"运动会","tag":"#运动","kinds":["运动"],"starts_at":%q,"opens_at":%q}`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	firstCfg := strings.Replace(cfg, now.Add(time.Hour).Format(time.RFC3339), now.Add(6*time.Second).Format(time.RFC3339), 1)
	event := check(f.request(f.admin, "POST", "admin/task-box-events", firstCfg, ""), 200)["id"].(string)
	check(f.request(f.admin, "PUT", "admin/task-box-events/"+event+"/enabled", `{"enabled":true,"expected_version":1}`, ""), 200)
	input := fmt.Sprintf(`{"category":"task_box","title":"周末","body":"运动","campus":"wushan","task_box_event_id":%q,"expected_task_box_event_version":2}`, event)
	type attempt struct {
		key string
		rec *httptest.ResponseRecorder
	}
	replies := make(chan attempt, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			key := uuid.NewString()
			replies <- attempt{key, f.request(f.owner, "POST", "wishes", input, key)}
		}()
	}
	close(start)
	a, b := <-replies, <-replies
	if a.rec.Code != 201 {
		a, b = b, a
	}
	f.wish = check(a.rec, 201)["id"].(string)
	check(b.rec, 409)
	if !strings.Contains(b.rec.Body.String(), "TASK_BOX_ALREADY_CREATED") {
		t.Fatal("同期占用未明确反馈")
	}
	if check(f.request(f.owner, "POST", "wishes", input, a.key), 201)["id"] != f.wish {
		t.Fatal("同键重试新建了第二盒")
	}
	home := func() map[string]any { return read(f.owner, "me/task-boxes/home", 200) }
	if home()["box"].(map[string]any)["wish_id"] != f.wish {
		t.Fatal("首页没有返回占位原稿")
	}
	check(f.request(f.owner, "POST", "wishes/"+f.wish+"/submit-review", `{"expected_version":1,"content_version":1,"publish_intent":true}`, ""), 202)
	f.publish(t)
	path := "admin/task-box-events/" + event + "/wishes"
	check(f.request(f.admin, "GET", path, "", ""), 409)
	read(f.reviewer, path, 403)
	read(f.admin, path+"?completion=todo", 400)
	read(f.admin, path+"?page=1&page=2", 400)
	page := read(f.admin, path+"?q=周末", 200)
	if page["total"] != float64(1) {
		t.Fatal("关联列表缺少公开心愿")
	}
	item := page["items"].([]any)[0].(map[string]any)
	if len(item) != 4 || item["task_count"] != float64(0) || item["wish_id"] != f.wish {
		t.Fatal("摘要字段、数量不符")
	}
	read(f.admin, path+"/"+f.wish, 200)
	read(f.admin, path+"/"+f.wish+"/tasks", 404)
	visibility := "admin/content/wishes/" + f.wish + "/visibility"
	check(f.request(f.super, "PUT", visibility, `{"hidden":true,"expected_revision":0,"reason":"测试隐藏"}`, ""), 200)
	read(f.admin, path+"/"+f.wish, 404)
	if home()["can_create"] != true {
		t.Fatal("运营隐藏未释放名额")
	}
	newID := check(f.request(f.owner, "POST", "wishes", input, ""), 201)["id"].(string)
	restore := func() *httptest.ResponseRecorder {
		return f.request(f.super, "PUT", visibility, `{"hidden":false,"expected_revision":1,"reason":"测试恢复"}`, "")
	}
	conflict := restore()
	check(conflict, 409)
	if !strings.Contains(conflict.Body.String(), "TASK_BOX_ALREADY_CREATED") {
		t.Fatal("恢复冲突未识别")
	}
	check(f.request(f.owner, "DELETE", "wishes/"+newID+"/draft", `{"expected_version":1}`, ""), 204)
	check(restore(), 200)
	if home()["box"].(map[string]any)["wish_id"] != f.wish {
		t.Fatal("恢复未重新占位")
	}

	// 跨两页共 21 张，最后一人只投一张，同名类别与称呼均不能去重。
	path = "wishes/" + f.wish + "/task-box-tasks"
	version := read(f.admin, "admin/task-box-events/"+event+"/wishes/"+f.wish, 200)["version"]
	body := confirmedBoxTask(fmt.Sprintf(`{"kind":"运动","body":"周末散步","expected_post_version":%.0f,"expected_task_box_event_version":2}`, version))
	ids := make([]string, 21)
	sender := f.student
	for i := range ids {
		if i > 0 && i%2 == 0 {
			sender = f.newSender(t)
		}
		ids[i] = check(f.request(sender, "POST", path, body, ""), 202)["id"].(string)
	}
	f.screen(t)
	for _, id := range ids {
		check(f.request(f.reviewer, "POST", "admin/task-box-reviews/"+id+"/decision", `{"decision":"approve","expected_version":1}`, ""), 200)
	}
	first := read(f.owner, path+"?page_size=20", 200)
	last := read(f.owner, path+"?page_size=20&page=2&list_version="+first["list_version"].(string), 200)
	if first["task_count"] != float64(21) || last["task_count"] != first["task_count"] || len(first["sealed_cards"].([]any)) != 20 || len(last["sealed_cards"].([]any)) != 1 || last["has_more"] != false {
		t.Fatal("21 张封存页统计不一致")
	}
	// 停收旧期仍可按同名类别跨期查找。新建另一期不占用旧期资格。
	check(f.request(f.admin, "PUT", "admin/task-box-events/"+event+"/enabled", `{"enabled":false,"expected_version":2}`, ""), 200)
	if read(f.student, "wishes?category=task_box&task_box_category=运动会", 200)["items"].([]any)[0].(map[string]any)["task_count"] != float64(21) {
		t.Fatal("停收影响计数")
	}
	f.open(t, event)
	next := check(f.request(f.admin, "POST", "admin/task-box-events", cfg, ""), 200)["id"].(string)
	check(f.request(f.admin, "PUT", "admin/task-box-events/"+next+"/enabled", `{"enabled":true,"expected_version":1}`, ""), 200)
	f.wish = check(f.request(f.owner, "POST", "wishes", strings.ReplaceAll(input, event, next), ""), 201)["id"].(string)
	check(f.request(f.owner, "POST", "wishes/"+f.wish+"/submit-review", `{"expected_version":1,"content_version":1,"publish_intent":true}`, ""), 202)
	f.publish(t)
	filter := "wishes?category=task_box&task_box_category=运动会&campus=wushan&limit=1"
	batch := read(f.student, filter, 200)
	second := read(f.student, filter+"&cursor="+batch["next_cursor"].(string), 200)
	if len(second["items"].([]any)) != 1 || len(read(f.student, "task-box-categories?q=运动", 200)["items"].([]any)) != 1 {
		t.Fatal("同名活动未合并筛选")
	}
}
