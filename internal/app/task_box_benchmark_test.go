package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const perfBoxSize = 20

// 夹具使用真实投递、审批和数据库时钟，失败时不回显请求或响应内容。
func (f boxFixture) perfWrite(t *testing.T, token, method, path, body string, want int) string {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Task-Box-Version", "1")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", uuid.NewString())
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	var result struct{ Data struct{ ID string } }
	if rec.Code != want || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Data.ID == "" {
		t.Fatalf("构造任务盒样本失败，HTTP %d，期望 %d", rec.Code, want)
	}
	return result.Data.ID
}

func preparePerfBox(t *testing.T, f *boxFixture) (string, []string) {
	t.Helper()
	now := time.Now().UTC()
	config := fmt.Sprintf(`{
		"name":"冬日","description":"本地观测","category":"任务盒","tag":"#冬日","kinds":["运动"],
		"starts_at":%q,"opens_at":%q
	}`, now.Add(-time.Hour).Format(time.RFC3339), now.Add(8*time.Second).Format(time.RFC3339Nano))
	event := f.perfWrite(t, f.admin, http.MethodPost, "admin/task-box-events", config, http.StatusOK)
	f.perfWrite(t, f.admin, http.MethodPut, "admin/task-box-events/"+event+"/enabled",
		`{"enabled":true,"expected_version":1}`, http.StatusOK)
	draft := fmt.Sprintf(`{
		"category":"task_box","title":"周末","body":"校园活动","campus":"wushan",
		"task_box_event_id":%q,"expected_task_box_event_version":2
	}`, event)
	f.wish = f.perfWrite(t, f.owner, http.MethodPost, "wishes", draft, http.StatusCreated)
	f.perfWrite(t, f.owner, http.MethodPost, "wishes/"+f.wish+"/submit-review",
		`{"expected_version":1,"content_version":1,"publish_intent":true}`, http.StatusAccepted)
	current := f.publish(t)
	body := fmt.Sprintf(`{
		"kind":"运动","body":"去操场","expected_post_version":%d,"expected_task_box_event_version":2
	}`, current.Version)
	ids := make([]string, perfBoxSize)
	sender := f.student
	for i := range ids {
		if i > 0 && i%2 == 0 {
			sender = f.newSender(t)
		}
		ids[i] = f.perfWrite(t, sender, http.MethodPost, "wishes/"+f.wish+"/task-box-tasks", confirmedBoxTask(body), http.StatusAccepted)
	}
	f.screen(t)
	for _, id := range ids {
		f.perfWrite(t, f.reviewer, http.MethodPost, "admin/task-box-reviews/"+id+"/decision",
			`{"expected_version":1,"decision":"approve"}`, http.StatusOK)
	}
	// 提前通过的任务具有同一个公开时间，次序必须由 ID 稳定决定。
	slices.Sort(ids)
	return event, ids
}

type perfBoxSample struct {
	elapsed time.Duration
	valid   bool
}

func (f boxFixture) perfRead(ctx context.Context, size int, ids []string) perfBoxSample {
	path := fmt.Sprintf("/api/v1/wishes/%s/task-box-tasks?page=1&page_size=%d", f.wish, size)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+f.owner)
	req.Header.Set("X-Task-Box-Version", "1")
	rec := httptest.NewRecorder()
	started := time.Now()
	f.router.ServeHTTP(rec, req)
	sample := perfBoxSample{elapsed: time.Since(started)}
	var envelope struct {
		Data struct {
			Items []struct{ ID, Status string }
			Total *int
			Event struct{ Phase string }
		}
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &envelope) != nil {
		return sample
	}
	page := envelope.Data
	if ids == nil {
		sample.valid = page.Event.Phase == "collecting" && page.Total == nil && len(page.Items) == 0
		return sample
	}
	if page.Event.Phase != "open" || page.Total == nil || *page.Total != len(ids) || len(page.Items) != size {
		return sample
	}
	for i, item := range page.Items {
		if item.Status != "approved" || item.ID != ids[i] {
			return sample
		}
	}
	sample.valid = true
	return sample
}

func observePerfBoxReads(t *testing.T, f boxFixture, event string, ids []string) {
	t.Helper()
	const readers, rounds = 8, 16
	ctx := t.Context()
	start := make(chan struct{})
	results := make(chan perfBoxSample, readers*rounds)
	for range readers {
		go func() {
			select {
			case <-ctx.Done():
				return
			case <-start:
			}
			for range rounds {
				results <- f.perfRead(ctx, perfBoxSize, ids)
			}
		}()
	}
	f.open(t, event)
	close(start)
	timings := make([]time.Duration, 0, cap(results))
	failures := 0
	for range cap(results) {
		sample := <-results
		if !sample.valid {
			failures++
		}
		timings = append(timings, sample.elapsed)
	}
	if failures != 0 {
		t.Fatalf("同时开盒后有 %d 次响应缺失、乱序或不可用", failures)
	}
	slices.Sort(timings)
	percentile := func(p int) time.Duration {
		return timings[(len(timings)*p+99)/100-1]
	}
	t.Logf("本机 Gin 到隔离 PG，任务 %d，并发 %d，请求 %d，P95 %s，P99 %s，异常 %d",
		len(ids), readers, len(timings), percentile(95), percentile(99), failures)
}

// 只在并发组全部结束后接入本夹具的查询回调，计入普通查询与 Raw().Scan()，不计事务边界。
func observePerfBoxSQL(t *testing.T, f boxFixture, ids []string) {
	t.Helper()
	count := 0
	var statement string
	var args []any
	probe := func(tx *gorm.DB) {
		if tx.DryRun {
			return
		}
		count++
		// 只采样带排序和分页的根楼查询，排除计数和批量读取的子楼。
		_, ordered := tx.Statement.Clauses["ORDER BY"]
		_, limited := tx.Statement.Clauses["LIMIT"]
		if tx.Statement.Table == "task_box_entries" && ordered && limited {
			statement = tx.Statement.SQL.String()
			args = slices.Clone(tx.Statement.Vars)
		}
	}
	const name = "test:task_box_read"
	callbacks := f.db.Callback()
	if err := callbacks.Query().After("gorm:query").Register(name, probe); err != nil {
		t.Fatal("注册查询计数失败")
	}
	defer callbacks.Query().Remove(name)
	if err := callbacks.Row().After("gorm:row").Register(name, probe); err != nil {
		t.Fatal("注册行查询计数失败")
	}
	defer callbacks.Row().Remove(name)
	measure := func(size int) int {
		count = 0
		statement = ""
		if !f.perfRead(t.Context(), size, ids).valid || count == 0 || statement == "" {
			t.Fatalf("每页 %d 条的读取或查询观测失败", size)
		}
		return count
	}
	single := measure(1)
	full := measure(perfBoxSize)
	t.Logf("愿主详情每页 1 条查询 %d 次，每页 %d 条查询 %d 次", single, perfBoxSize, full)
	if full > single {
		t.Fatal("任务数量增加时详情查询次数增长")
	}
	// 复用实际分页语句和参数，只记录计划摘要，不输出 SQL、条件或数据。
	db, err := f.db.DB()
	if err != nil {
		t.Fatal("隔离数据库连接不可用")
	}
	var raw []byte
	explain := "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) " + statement
	if err := db.QueryRowContext(t.Context(), explain, args...).Scan(&raw); err != nil {
		t.Fatal("读取分页执行计划失败")
	}
	var plan []struct {
		Plan struct {
			Node  string  `json:"Node Type"`
			Rows  float64 `json:"Actual Rows"`
			Hits  int     `json:"Shared Hit Blocks"`
			Reads int     `json:"Shared Read Blocks"`
		}
		ExecutionMS float64 `json:"Execution Time"`
	}
	if json.Unmarshal(raw, &plan) != nil || len(plan) != 1 {
		t.Fatal("分页执行计划无法解析")
	}
	root := plan[0].Plan
	if root.Rows != perfBoxSize {
		t.Fatalf("分页执行计划与实际返回行数不符，返回 %.0f，期望 %d", root.Rows, perfBoxSize)
	}
	t.Logf("任务分页 EXPLAIN ANALYZE，根节点 %s，实际行数 %.0f，共享块命中 %d，读取 %d，执行 %.3f ms",
		root.Node, root.Rows, root.Hits, root.Reads, plan[0].ExecutionMS)
}

// observeSealedReads 在同一批卡上对照摘要、完整封存页和单张读取，统计每次访问的实际查询。
func observeSealedReads(t *testing.T, f boxFixture) {
	t.Helper()
	count := 0
	probe := func(tx *gorm.DB) {
		if !tx.DryRun {
			count++
		}
	}
	const name = "test:task_box_sealed"
	callbacks := f.db.Callback()
	if err := callbacks.Query().After("gorm:query").Register(name, probe); err != nil {
		t.Fatal(err)
	}
	defer callbacks.Query().Remove(name)
	if err := callbacks.Row().After("gorm:row").Register(name, probe); err != nil {
		t.Fatal(err)
	}
	defer callbacks.Row().Remove(name)
	detail := "wishes/" + f.wish + "/task-box-tasks?page=1&page_size="
	var single int
	for _, read := range []struct {
		name, path string
		cards      int
	}{
		{"本人首页", "me/task-boxes/home", 0},
		{"广场跨期", "wishes?category=task_box&task_box_category=任务盒", 0},
		{"封存一张", detail + "1", 1},
		{"封存整页", detail + fmt.Sprint(perfBoxSize), perfBoxSize},
	} {
		var times []time.Duration
		for range 10 {
			count = 0
			start := time.Now()
			result := f.previewRead(t, f.owner, read.path, 200)
			times = append(times, time.Since(start))
			if read.cards > 0 {
				if result["task_count"] != float64(perfBoxSize) || len(result["sealed_cards"].([]any)) != read.cards {
					t.Fatal("封存页未按期望填充")
				}
			} else {
				card := result["box"]
				if card == nil {
					card = result["items"].([]any)[0]
				}
				if card.(map[string]any)["task_count"] != float64(perfBoxSize) || len(card.(map[string]any)["card_kinds"].([]any)) != 5 {
					t.Fatal("卡片摘要合计错误")
				}
			}
		}
		if read.cards == 1 {
			single = count
		}
		if count <= 0 || read.cards == perfBoxSize && count > single {
			t.Fatal("封存读取存在按卡追加的查询")
		}
		slices.Sort(times)
		t.Logf("开盒前 %s，每次 %d 条 SQL，10 次请求中位数 %s，最大值 %s", read.name, count, times[4], times[9])
	}
}

// TestPostgresTaskBoxPerformance 在隔离实例观测同刻开盒及分页查询次数，不把本机时间当作线上容量门槛。
func TestPostgresTaskBoxPerformance(t *testing.T) {
	f := testBox(t)
	event, ids := preparePerfBox(t, &f)
	if !f.perfRead(t.Context(), perfBoxSize, nil).valid {
		t.Fatal("开盒前应隐藏所有已审任务及总量")
	}
	observeSealedReads(t, f)
	observePerfBoxReads(t, f, event, ids)
	observePerfBoxSQL(t, f, ids)
}
