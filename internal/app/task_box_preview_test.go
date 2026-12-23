package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

func (f boxFixture) previewRead(t *testing.T, actor, path string, status int) map[string]any {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/v1/"+path, nil)
	req.Header.Set("X-Task-Box-Version", "1")
	req.Header.Set("X-Task-Box-Read-Version", "2")
	if actor != "" {
		req.Header.Set("Authorization", "Bearer "+actor)
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	var out struct {
		Data      map[string]any
		ErrorCode string `json:"error_code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != status {
		t.Fatalf("读取 %s 实际 %d 期望 %d，错误码 %s", path, rec.Code, status, out.ErrorCode)
	}
	if (status == 200) != (rec.Header().Get("X-Task-Box-Read-Version") == "2") || status == 200 && rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("能力回显或缓存策略错误")
	}
	return out.Data
}

// TestPostgresTaskBoxPreview 从新旧双端核对授权、封存翻页、并发额度、改稿、失效和按时展示。
func TestPostgresTaskBoxPreview(t *testing.T) {
	f := testBoxWithReview(t, func(text string) bool { return text == "保密内容" })
	read := func(actor, path string, status int) map[string]any {
		t.Helper()
		return f.previewRead(t, actor, path, status)
	}
	write := func(actor, method, path, body, key string, status int) map[string]any {
		t.Helper()
		rec := f.request(actor, method, path, body, key)
		var result struct {
			Data      map[string]any
			ErrorCode string `json:"error_code"`
		}
		if json.Unmarshal(rec.Body.Bytes(), &result) != nil || rec.Code != status {
			t.Fatalf("写入 %s %s 实际 %d 期望 %d，错误码 %s", method, path, rec.Code, status, result.ErrorCode)
		}
		return result.Data
	}
	const home = "me/task-boxes/home"
	if data := read(f.owner, home, 200); data["can_create"] != false || data["event"] != nil || data["box"] != nil {
		t.Fatal("无活动时返回了发起入口")
	}
	cfg := fmt.Sprintf(`{"name":"跨年","description":"联合验证","category":"　运动会 ","tag":"#运动","kinds":["运动"],"starts_at":%q,"opens_at":%q}`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	event := write(f.admin, "POST", "admin/task-box-events", cfg, "", 200)["id"].(string)
	toggle := "admin/task-box-events/" + event + "/enabled"
	write(f.admin, "PUT", toggle, `{"enabled":true,"expected_version":1}`, "", 200)
	active := read(f.owner, home, 200)["event"].(map[string]any)
	if active["name"] != "跨年" || active["description"] != "联合验证" || active["category"] != "　运动会 " {
		t.Fatal("首页未使用管理端配置的本期文案")
	}
	if read(f.owner, home, 200)["can_create"] != true {
		t.Fatal("收集期缺少创建资格")
	}
	input := fmt.Sprintf(`{"category":"task_box","title":"运动计划","body":"运动","campus":"wushan","task_box_event_id":%q,"expected_task_box_event_version":2}`, event)
	f.wish = write(f.owner, "POST", "wishes", input, "", 201)["id"].(string)
	base := "wishes/" + f.wish
	write(f.owner, "POST", base+"/submit-review", `{"expected_version":1,"content_version":1,"publish_intent":true}`, "", 202)
	if read(f.owner, home, 200)["box"].(map[string]any)["review_stage"] != "processing" {
		t.Fatal("本人首页缺少审核进度")
	}
	current := f.publish(t)
	other := f.newSender(t)
	otherID := write(other, "POST", "wishes", input, "", 201)["id"].(string)
	write(other, "POST", "wishes/"+otherID+"/submit-review", `{"expected_version":1,"content_version":1,"publish_intent":true}`, "", 202)
	f.scanWishWithPauses(t, command.TaskBoxPauses{PauseOwners: true})
	var unpublished entity.Wish
	if err := f.db.Take(&unpublished, "id=?", otherID).Error; err != nil || unpublished.State != "ready" || unpublished.PublishIntent {
		t.Fatal("暂停发起后审核通过仍发布或保留了自动发布意愿", err)
	}
	path := base + "/task-box-tasks"
	send := confirmedBoxTask(fmt.Sprintf(`{"kind":"运动","body":"保密内容","expected_post_version":%d,"expected_task_box_event_version":2}`, current.Version))
	type attempt struct {
		key string
		rec *httptest.ResponseRecorder
	}
	start, results := make(chan struct{}), make(chan attempt, 3)
	for range 3 {
		go func() {
			<-start
			key := uuid.NewString()
			results <- attempt{key, f.request(f.student, "POST", path, send, key)}
		}()
	}
	close(start)
	var ids []string
	for range 3 {
		a := <-results
		if a.rec.Code == 409 && strings.Contains(a.rec.Body.String(), "TASK_BOX_CARD_LIMIT") {
			continue
		}
		var r struct{ Data struct{ ID string } }
		if a.rec.Code != 202 || json.Unmarshal(a.rec.Body.Bytes(), &r) != nil || r.Data.ID == "" {
			t.Fatalf("并发投递结果错误 HTTP %d", a.rec.Code)
		}
		ids = append(ids, r.Data.ID)
		if write(f.student, "POST", path, send, a.key, 202)["id"] != r.Data.ID {
			t.Fatal("重放重复占位")
		}
	}
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Fatal("并发主动投递未正确限额")
	}
	private := "me/task-box-tasks/" + ids[0]
	if read(f.student, private, 200)["body"] != "保密内容" {
		t.Fatal("作者在排队筛查期间不能核对自己的新卡")
	}
	read(f.owner, private, 404)
	read(other, private, 404)
	read("bad-session", "task-box-events", 401)
	write(other, "PUT", private, `{"body":"越权","expected_revision":1,"expected_task_box_event_version":2}`, "", 404)
	write(f.student, "PUT", private, `{"body":"篡改","kind":"其他","expected_revision":1,"expected_task_box_event_version":2}`, "", 400)
	read("", private, 401)
	if read(f.student, path, 200)["quota"].(map[string]any)["remaining"] != float64(0) {
		t.Fatal("待审任务没有占额")
	}
	f.screen(t)
	approve := func(id string, version, code int) {
		t.Helper()
		write(f.reviewer, "POST", "admin/task-box-reviews/"+id+"/decision", fmt.Sprintf(`{"expected_version":%d,"decision":"approve"}`, version), "", code)
	}
	review := read(f.reviewer, "admin/task-box-reviews?type=task", 200)["items"].([]any)
	if len(review) != 2 || review[0].(map[string]any)["sealed_preview_version"] != float64(1) {
		t.Fatal("审核端未区分新卡")
	}
	for _, id := range ids {
		approve(id, 1, 200)
	}
	if old := f.request(f.owner, "GET", path, "", ""); old.Code != 200 || strings.Contains(old.Body.String(), "sealed_cards") || strings.Contains(old.Body.String(), "task_count") {
		t.Fatal("旧读泄漏新字段")
	}
	first := read(f.owner, path+"?page_size=1", 200)
	card := first["sealed_cards"].([]any)[0].(map[string]any)
	if len(card) != 2 || card["label"] != "出题人" || card["kind"] != "运动" || first["task_count"] != float64(2) || first["has_more"] != true || first["total"] != nil || first["completed_count"] != nil {
		t.Fatal("预告字段不正确")
	}
	next := path + "?page_size=1&page=2&list_version=" + first["list_version"].(string)
	if read(f.owner, next, 200)["has_more"] != false {
		t.Fatal("跨页结果不正确")
	}
	if categories := read("", "task-box-categories?q=运动", 200)["items"].([]any); len(categories) != 1 || categories[0].(map[string]any)["name"] != "运动会" {
		t.Fatal("公开类别裁剪失败")
	}
	filter := "wishes?category=task_box&task_box_category=运动会"
	read("", filter+"&task_box_event_id="+event, 400)
	items := read("", filter, 200)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["task_count"] != float64(2) {
		t.Fatal("广场批量统计失败")
	}
	if items[0].(map[string]any)["task_box_event_name"] != active["name"] {
		t.Fatal("广场未带回所属活动名称")
	}
	if c := read("", base+"?projection=plaza", 200)["public"].(map[string]any); len(c["card_kinds"].([]any)) != 2 || c["comment_count"] != float64(0) {
		t.Fatal("封存摘要错误")
	}
	if c := read(f.owner, home, 200)["box"].(map[string]any); c["task_count"] != float64(2) || c["completed_count"] != nil {
		t.Fatal("本人首页错误")
	}
	if err := f.db.Exec("UPDATE public.accounts SET hide_identity_tags=true WHERE id=(SELECT author_id FROM public.task_box_entries WHERE id=?)", ids[0]).Error; err != nil {
		t.Fatal(err)
	}
	read(f.owner, next, 409)
	if read("", path, 200)["sealed_cards"].([]any)[0].(map[string]any)["label"] != "小鲤鱼" {
		t.Fatal("隐藏标签后仍暴露半匿名称呼")
	}
	if err := f.db.Exec("UPDATE public.accounts SET hide_identity_tags=false WHERE id=(SELECT author_id FROM public.task_box_entries WHERE id=?)", ids[0]).Error; err != nil {
		t.Fatal(err)
	}
	edit := `{"body":"新稿","expected_revision":1,"expected_task_box_event_version":2}`
	key := uuid.NewString()
	resolve := func(k string) map[string]any {
		return write(f.student, "POST", private+"/resolve", fmt.Sprintf(`{"key":%q}`, k), "", 200)
	}
	if resolve(key)["status"] != "not_accepted" {
		t.Fatal("核实未封闭旧改稿键")
	}
	write(f.student, "PUT", private, edit, key, 409)
	key = uuid.NewString()
	// 已修复但仍在退避中的旧稿不应阻止新稿重新筛查。
	if e := f.db.Exec("UPDATE public.task_box_entries SET screen_attempts=1,screen_next_at=clock_timestamp()+interval '1 hour' WHERE id=?", ids[0]).Error; e != nil {
		t.Fatal(e)
	}
	write(f.student, "PUT", private, edit, key, 200)
	var cleared bool
	if e := f.db.Raw("SELECT screen_attempts=0 AND screen_next_at IS NULL AND NOT screen_attention FROM public.task_box_entries WHERE id=?", ids[0]).Scan(&cleared).Error; e != nil || !cleared {
		t.Fatal("改稿未解除退避", e)
	}
	write(f.student, "PUT", private, edit, key, 200)
	write(f.student, "PUT", private, edit, uuid.NewString(), 409)
	if resolve(key)["version"] != float64(2) || read(f.student, private, 200)["body"] != "新稿" {
		t.Fatal("改稿回执丢失")
	}
	approve(ids[0], 1, 409)
	reviewing := read(f.student, path, 200)
	if reviewing["task_count"] != float64(1) || reviewing["quota"].(map[string]any)["used"] != float64(2) {
		t.Fatal("重审没有撤下旧卡面或重复计额")
	}
	f.screen(t)
	// 新稿不沿用旧正文的微信复核标记。自动通过后，迟到的人工决定不能再生效。
	approve(ids[0], 3, 409)
	if read(f.student, path, 200)["task_count"] != float64(2) {
		t.Fatal("改稿未按本版检测结论自动通过")
	}
	write(f.student, "POST", "task-box-tasks/"+ids[1]+"/withdraw", `{"expected_version":1}`, "", 200)
	if read(f.student, path, 200)["quota"].(map[string]any)["remaining"] != float64(1) {
		t.Fatal("撤回未释放")
	}
	// 模拟升级前有一条缺少确认版本的记录。不能为旧卡生成预告或私有正文入口。
	var row entity.TaskBoxEntry
	if err := f.db.Take(&row, "id=?", ids[0]).Error; err != nil {
		t.Fatal(err)
	}
	originalID := row.ID
	hash := uuid.NewString()
	row.ID, row.Receipt, row.SealedPreviewVersion = uuid.NewString(), &hash, nil
	if err := f.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	mixed := read("", path, 200)
	if mixed["task_count"] != float64(2) || mixed["legacy_sealed_count"] != float64(1) || len(mixed["sealed_cards"].([]any)) != 1 {
		t.Fatal("旧卡不应提前展示")
	}
	read(f.student, "me/task-box-tasks/"+row.ID, 404)
	if err := f.db.Delete(&row).Error; err != nil {
		t.Fatal(err)
	}
	// 同一条任务隔离时即使筛查不递增版本，也不能读取、覆盖或者释放名额。
	third := write(f.student, "POST", path, send, "", 202)["id"].(string)
	if err := f.db.Exec("UPDATE public.task_box_entries SET screening='isolated' WHERE id=?", third).Error; err != nil {
		t.Fatal(err)
	}
	read(f.student, "me/task-box-tasks/"+third, 404)
	write(f.student, "PUT", "me/task-box-tasks/"+third, edit, "", 404)
	write(f.student, "POST", path, send, "", 409)
	write(f.admin, "PUT", toggle, `{"enabled":false,"expected_version":2}`, "", 200)
	if read(f.owner, home, 200)["event"] != nil {
		t.Fatal("停收后仍显示首页卡片")
	}
	write(f.student, "PUT", private, edit, "", 409)
	if err := f.db.Exec("UPDATE public.task_box_events SET opens_at=clock_timestamp()-interval '1 second' WHERE id=?", event).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Exec("UPDATE public.task_box_entries SET visible_from=clock_timestamp()-interval '1 second' WHERE id=?", originalID).Error; err != nil {
		t.Fatal(err)
	}
	opened := read("", path, 200)
	if opened["sealed_cards"] != nil || opened["completed_count"] != float64(0) || opened["items"].([]any)[0].(map[string]any)["body"] != "新稿" {
		t.Fatal("开盒后公开正文错误")
	}
}
