package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestPostgresTaskBoxActivity 验证不同期次争用同一启用名额，游客可独立翻阅开盒历史。
func TestPostgresTaskBoxActivity(t *testing.T) {
	f := testBox(t)
	now := time.Now().UTC()
	create := func(start, open time.Time) string {
		t.Helper()
		body := fmt.Sprintf(
			`{"name":"校园任务盒","description":"","category":"任务盒","tag":"#校园","kinds":["运动"],"starts_at":%q,"opens_at":%q}`,
			start.Format(time.RFC3339), open.Format(time.RFC3339),
		)
		rec := f.request(f.admin, http.MethodPost, "admin/task-box-events", body, "")
		var out struct{ Data struct{ ID string } }
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Data.ID == "" {
			t.Fatalf("新建期次失败：HTTP %d %s", rec.Code, rec.Body)
		}
		return out.Data.ID
	}
	first := create(now.Add(time.Hour), now.Add(2*time.Hour))
	next := create(now.Add(3*time.Hour), now.Add(4*time.Hour))
	toggle := func(id string) string { return "admin/task-box-events/" + id + "/enabled" }
	const enable = `{"enabled":true,"expected_version":1}`
	type attempt struct {
		id, code string
		status   int
	}
	results := make(chan attempt, 2)
	start := make(chan struct{})
	for _, target := range []struct{ id, token string }{{first, f.admin}, {next, f.super}} {
		go func() {
			<-start
			rec := f.request(target.token, http.MethodPut, toggle(target.id), enable, "")
			var out struct {
				ErrorCode string `json:"error_code"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
			results <- attempt{target.id, out.ErrorCode, rec.Code}
		}()
	}
	close(start)
	var enabled, rejected string
	for range 2 {
		result := <-results
		switch {
		case result.status == http.StatusOK:
			enabled = result.id
		case result.status == http.StatusConflict && result.code == "TASK_BOX_ALREADY_ENABLED":
			rejected = result.id
		default:
			t.Fatalf("启用结果不符：HTTP %d %s", result.status, result.code)
		}
	}
	if enabled == "" || rejected == "" {
		t.Fatal("并发启用没有收敛为一期")
	}
	if err := f.db.Exec("UPDATE public.task_box_events SET enabled=true WHERE id=?", rejected).Error; err == nil {
		t.Fatal("数据库允许直接启用第二期")
	}
	if rec := f.request("", http.MethodGet, "task-box-events/"+enabled, "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("预约期提前公开：HTTP %d", rec.Code)
	}
	if rec := f.request(f.admin, http.MethodPut, toggle(enabled), `{"enabled":false,"expected_version":2}`, ""); rec.Code != http.StatusOK {
		t.Fatalf("关闭一期失败：HTTP %d %s", rec.Code, rec.Body)
	}
	if rec := f.request(f.admin, http.MethodPut, toggle(rejected), enable, ""); rec.Code != http.StatusOK {
		t.Fatalf("释放名额后启用失败：HTTP %d %s", rec.Code, rec.Body)
	}
	// 在隔离库推进开盒时刻，比用等待跨越长预约窗口更稳定。
	if err := f.db.Exec("UPDATE public.task_box_events SET starts_at=?, opens_at=? WHERE id=?", now.Add(-2*time.Hour), now.Add(-time.Hour), rejected).Error; err != nil {
		t.Fatal(err)
	}
	closed := uuid.NewString()
	if err := f.db.Exec(`INSERT INTO public.task_box_events
		(id, name, description, category, tag, kinds, starts_at, opens_at, started)
		SELECT ?, name, description, category, tag, kinds, starts_at - interval '2 hours', opens_at - interval '2 hours', true
		FROM public.task_box_events WHERE id=?`, closed, rejected).Error; err != nil {
		t.Fatal(err)
	}
	for index, item := range []struct{ id, phase string }{{rejected, "open"}, {closed, "closed"}} {
		path := fmt.Sprintf("task-box-events/history?page=%d&page_size=1", index+1)
		rec := f.request("", http.MethodGet, path, "", "")
		var archive struct {
			Data struct {
				Items []struct{ ID, Phase string }
				Total int
			}
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &archive) != nil ||
			archive.Data.Total != 2 || len(archive.Data.Items) != 1 ||
			archive.Data.Items[0].ID != item.id || archive.Data.Items[0].Phase != item.phase {
			t.Fatalf("往期按开盒时刻分页结果不符：HTTP %d %s", rec.Code, rec.Body)
		}
	}
	if rec := f.request(f.admin, http.MethodPut, toggle(enabled), `{"enabled":true,"expected_version":3}`, ""); rec.Code != http.StatusConflict {
		t.Fatalf("已开盒的启用期没有保留名额：HTTP %d", rec.Code)
	}
}
