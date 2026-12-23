package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/calm195/liyuanci-backend-go/internal/config"
	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
)

var measuredLists = []string{"wishes", "stories", "me/wishes", "me/applications", "whispers/posts"}

// TestListSwitches 验证每个入口独立开关，不影响写入、详情或未配置的进程。
func TestListSwitches(t *testing.T) {
	paths := append(slices.Clone(measuredLists), "admin/task-box-reviews", "admin/content/wishes")
	for i := range paths {
		var c config.Content
		switches := []*bool{&c.BatchWishes, &c.BatchStories, &c.BatchOwn, &c.BatchApplications, &c.BatchWhispers, &c.BatchBoxReviews, &c.BatchAdminSearch}
		*switches[i] = true
		for j, path := range paths {
			for _, method := range []string{"GET", "POST"} {
				handler := listHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					if contentquery.BatchEnabled(r.Context()) != (i == j && method == "GET") {
						t.Fatal(path, method)
					}
				}), c)
				handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, "/api/v1/"+path+"?batch=true", nil))
			}
		}
	}
}

func measuredRequest(ctx context.Context, path, token string) *http.Request {
	req := httptest.NewRequestWithContext(ctx, "GET", "/api/v1/"+path+"?limit=20", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Wish-Identity-Version", "2")
	req.Header.Set("X-Task-Box-Version", "1")
	if path == "wishes" || path == "me/wishes" {
		req.Header.Set("X-Task-Box-Read-Version", "2")
	}
	req.Header.Set("X-Comment-Experience-Version", "1")
	req.Header.Set("X-Content-Notice-Version", "2")
	req.Header.Set("X-Content-Topics-Version", "2")
	req.Header.Set("X-Author-Verification-Version", "1")
	if path == "whispers/posts" {
		req.Header.Set("X-Whisper-Media-Version", "1")
		req.Header.Set("X-Whisper-Anonymous-Name-Version", "1")
	}
	return req
}

// TestPostgresTelemetryPerformance 对同一批请求交错启停增量采样。计时不进入普通单测及竞态套件。
func TestPostgresTelemetryPerformance(t *testing.T) {
	f, w, p := perfLists(t)
	logs, seen := observer.New(zap.InfoLevel)
	logger := zap.New(logs)
	r := httpapi.New(logger, nil)
	r.Use(httpapi.WishIdentityCapability())
	for _, e := range []error{httpapi.RegisterWishes(r, w), httpapi.RegisterStories(r, w), httpapi.RegisterApplications(r, w), httpapi.RegisterWhispers(r, p)} {
		if e != nil {
			t.Fatal(e)
		}
	}
	cfg := config.Content{BatchWishes: true, BatchOwn: true, BatchApplications: true, BatchStories: true, BatchWhispers: true}
	baseline := listHandler(r, config.Content{})
	batched := listHandler(r, cfg)
	// 压测时保留相同请求完成日志，按请求标识关联，不将本机请求耗时用作服务端计时。
	request := func(h http.Handler, path string) ([]byte, int64) {
		t.Helper()
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, measuredRequest(t.Context(), path, f.student))
		var response struct {
			Data struct{ Items []json.RawMessage } `json:"data"`
		}
		if rr.Code != 200 || json.Unmarshal(rr.Body.Bytes(), &response) != nil || len(response.Data.Items) != 20 {
			t.Fatalf("%s HTTP %d 实际条数 %d", path, rr.Code, len(response.Data.Items))
		}
		entries := seen.TakeAll()
		if len(entries) != 1 {
			t.Fatal("请求日志条数", len(entries))
		}
		fields := entries[0].ContextMap()
		if fields["event"] != "http_request_completed" || fields["request_id"] != rr.Header().Get("X-Request-ID") || fields["path"] != "/api/v1/"+path {
			t.Fatal("请求关联错误", path)
		}
		return rr.Body.Bytes(), fields["duration_us"].(int64)
	}
	for _, path := range measuredLists {
		a, _ := request(baseline, path)
		b, _ := request(batched, path)
		var x, y struct {
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil || !bytes.Equal(x.Data, y.Data) {
			t.Fatal("HTTP 投影不同", path)
		}
	}
	groups := [2]map[string][]int64{{}, {}}
	for round := range 3 {
		for _, mode := range []int{round % 2, 1 - round%2} {
			func() {
				samples := make(map[string][]int64)
				if mode == 1 {
					core, events := observer.New(zap.InfoLevel)
					stop := startTelemetry(t.Context(), f.db, zap.New(core), "content", "", true)
					defer func() {
						stop()
						if events.FilterMessage("任务队列采样").Len() == 0 || events.FilterMessage("任务队列采集失败").Len() > 0 {
							t.Fatal("缺少采样")
						}
					}()
				}
				for range 100 {
					for _, path := range measuredLists {
						_, us := request(batched, path)
						samples[path] = append(samples[path], us)
					}
				}
				for _, path := range measuredLists {
					slices.Sort(samples[path])
					groups[mode][path] = append(groups[mode][path], samples[path][94])
				}
			}()
		}
	}
	for _, path := range measuredLists {
		off, on := groups[0][path], groups[1][path]
		t.Logf("%s 采样关/开三轮 P95 微秒 %v / %v", path, off, on)
		slices.Sort(off)
		slices.Sort(on)
		if on[1]-off[1] > max(2000, off[1]/20) {
			t.Errorf("%s 增幅超限", path)
		}
	}
	verifyPoolWait(t, f)
}

// 用单连接制造等待，队列超时必须报告缺测，池统计应能看见等待。
func verifyPoolWait(t *testing.T, f boxFixture) {
	pool, err := f.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	original := pool.Stats()
	pool.SetMaxOpenConns(1)
	defer pool.SetMaxOpenConns(original.MaxOpenConnections)
	conn, err := pool.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, e := readQueues(ctx, f.db); e == nil {
		t.Fatal("单连接占用未超时")
	}
	core, events := observer.New(zap.InfoLevel)
	stats := samplePool(f.db, zap.New(core), "test", "", original)
	samplePool(f.db, zap.New(core), "test", "", stats)
	rows := events.All()
	if len(rows) != 2 || rows[0].ContextMap()["wait_count"] != int64(1) || rows[1].ContextMap()["wait_count"] != int64(0) {
		t.Fatal("等待增量未按采样周期归零")
	}
	if stats.WaitCount <= original.WaitCount || stats.WaitDuration <= original.WaitDuration {
		t.Fatal("缺少连接等待")
	}
}

func TestJournalStatus(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot")
	check := func(path string, want int64, state string) {
		t.Helper()
		if n, s := journalStatus(path); n != want || s != state {
			t.Fatal(n, s)
		}
	}
	check("", -1, "disabled")
	check(dir, -1, "unavailable")
	check(path, -1, "missing")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	check(path, -1, "unavailable")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	check(path, 2, "present")
	if fields := sampleHost(path); fields != nil {
		if _, ok := fields["journal_available_bytes"]; !ok {
			t.Fatal("缺少账本目录可用空间")
		}
	}
}
