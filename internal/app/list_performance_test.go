package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// TestPostgresListPerformance 对同一批合法合成记录核对各页实际查询次数与响应。
func TestPostgresListPerformance(t *testing.T) {
	f, w, p := perfLists(t)
	db := f.db
	count := 0
	var recording bool
	var selects []planQuery
	probe := func(q *gorm.DB) {
		if !q.DryRun {
			count++
			if recording && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(q.Statement.SQL.String())), "SELECT") {
				selects = append(selects, planQuery{sql: strings.Clone(q.Statement.SQL.String()), args: append([]any{}, q.Statement.Vars...)})
			}
		}
	}
	cb := db.Callback()
	const keyName = "test:lists"
	if err := cb.Query().After("gorm:query").Register(keyName, probe); err != nil {
		t.Fatal(err)
	}
	defer cb.Query().Remove(keyName)
	if err := cb.Row().After("gorm:row").Register(keyName, probe); err != nil {
		t.Fatal(err)
	}
	defer cb.Row().Remove(keyName)
	if err := cb.Raw().After("gorm:raw").Register(keyName, probe); err != nil {
		t.Fatal(err)
	}
	defer cb.Raw().Remove(keyName)
	for _, read := range []struct {
		name string
		run  func(context.Context, int) (any, error)
	}{
		{"own", func(ctx context.Context, n int) (any, error) { return w.Own(ctx, f.student, "", wish.Query{Limit: n}) }},
		{"applications", func(ctx context.Context, n int) (any, error) {
			return w.OwnApplications(ctx, f.student, "", wish.ApplicationQuery{Limit: n})
		}},
		{"signed-wishes", func(ctx context.Context, n int) (any, error) {
			return w.List(ctx, "", wish.Query{ViewerToken: f.student, Limit: n})
		}},
		{"signed-whispers", func(ctx context.Context, n int) (any, error) {
			return p.ListPosts(ctx, f.student, "", false, whisper.Query{Limit: n})
		}},
		{"wishes", func(ctx context.Context, n int) (any, error) { return w.List(ctx, "", wish.Query{Limit: n}) }},
		{"stories", func(ctx context.Context, n int) (any, error) { return w.Stories(ctx, "", "", n) }},
		{"whispers", func(ctx context.Context, n int) (any, error) {
			return p.ListPosts(ctx, "", "", false, whisper.Query{Limit: n})
		}},
	} {
		var expected int
		for _, n := range []int{1, 20, 50} {
			count = 0
			out, e := read.run(t.Context(), n)
			if e != nil {
				t.Fatal(read.name, e)
			}
			raw, e := json.Marshal(out)
			var page struct{ Items []json.RawMessage }
			if e != nil || json.Unmarshal(raw, &page) != nil || len(page.Items) != n {
				t.Fatalf("%s 条数错误 %d", read.name, len(page.Items))
			}
			before := count
			count = 0
			recording = n == 20
			selects = nil
			start := time.Now()
			fast, e := read.run(contentquery.WithBatch(t.Context()), n)
			if e != nil {
				t.Fatal(read.name, e)
			}
			recording = false
			elapsed := time.Since(start)
			got, e := json.Marshal(fast)
			if e != nil || !bytes.Equal(raw, got) {
				t.Fatalf("%s %d 响应不一致", read.name, n)
			}
			t.Logf("%s %d 条 SQL %d -> %d 耗时 %s", read.name, n, before, count, elapsed)
			if n == 20 {
				inspectPlans(t, db, read.name, selects)
			}
			if expected == 0 {
				expected = count
			}
			if count != expected || count > before || n == 20 && count*10 > before*3 {
				t.Errorf("%s 查询次数超限", read.name)
			}
		}
	}
}

func perfService(t *testing.T, f boxFixture) (*wish.Service, *securedata.Codec, command.Config) {
	t.Helper()
	log := zap.NewNop()
	codec, err := securedata.New(local.Keys{Key: bytes.Repeat([]byte{71}, 32), Logger: log}, log)
	if err != nil {
		t.Fatal(err)
	}
	cfg := command.Config{Timeout: 8 * time.Second, LockTimeout: time.Second, ReceiptTTL: time.Hour, MaxAttempts: 3}
	w, err := wish.NewService(f.db, log, codec, nil, wish.ServiceConfig{Command: cfg, ReceiptKey: bytes.Repeat([]byte{72}, 32), MaxStoryBytes: 65536})
	if err != nil {
		t.Fatal(err)
	}
	w.SetPublicTextCheck(func(context.Context, *gorm.DB, string, int, []string) error { return nil })
	return w, codec, cfg
}

func perfLists(t *testing.T) (boxFixture, *wish.Service, *whisper.Service) {
	t.Helper()
	f := testBox(t)
	db := f.db
	w, codec, cfg := perfService(t, f)
	key := bytes.Repeat([]byte{42}, 32)
	p, err := whisper.NewService(db, zap.NewNop(), codec, hashtagReadDeps{}, hashtagReadDeps{}, nil, whisper.Config{Command: cfg, Enabled: true, CursorKey: key, ReceiptKey: key})
	if err != nil {
		t.Fatal(err)
	}
	seed, err := os.ReadFile("testdata/hashtags.sql")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 51; i++ {
		if err := db.Exec(strings.ReplaceAll(string(seed), "dc020043", fmt.Sprintf("%08x", i))).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 51; i++ {
		_, err = w.Create(t.Context(), f.student, uuid.NewString(), "", wish.ContentInput{Category: "help", Campus: "wushan", Body: "希望一起读书"})
		if err != nil {
			t.Fatal("草稿", err)
		}
		_, err = w.Apply(t.Context(), f.student, uuid.NewString(), "", fmt.Sprintf("%08x-0000-4000-8000-000000000011", i), wish.ApplicationInput{Message: "一起读书", WishContentVersion: 1})
		if err != nil {
			t.Fatal("应愿", err)
		}
	}
	return f, w, p
}

// 只在隔离夹具的计数窗口之外重放只读语句，不输出 SQL、执行计划过滤条件或任何绑定值。
type planQuery struct {
	sql  string
	args []any
}

func inspectPlans(t *testing.T, db *gorm.DB, route string, queries []planQuery) {
	t.Helper()
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	type plan struct {
		Duration float64 `json:"Execution Time"`
		Node     struct {
			Rows float64 `json:"Actual Rows"`
			Read int64   `json:"Shared Read Blocks"`
			Hit  int64   `json:"Shared Hit Blocks"`
			Type string  `json:"Node Type"`
		} `json:"Plan"`
	}
	var slowest plan
	for i, query := range queries {
		var raw []byte
		e := tx.QueryRowContext(t.Context(), "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+query.sql, query.args...).Scan(&raw)
		var plans []plan
		decodeErr := json.Unmarshal(raw, &plans)
		if e != nil || decodeErr != nil || len(plans) != 1 {
			t.Fatalf("%s 第 %d 个只读计划失败，数据库 %T，解析 %T", route, i+1, e, decodeErr)
		}
		if plans[0].Duration > slowest.Duration {
			slowest = plans[0]
		}
	}
	if len(queries) == 0 {
		t.Fatal("未采集只读查询")
	}
	t.Logf("%s 复核 %d 个计划，最慢 %s %.3f ms 输出 %.0f 行，读块 %d，命中块 %d", route, len(queries), slowest.Node.Type, slowest.Duration, slowest.Node.Rows, slowest.Node.Read, slowest.Node.Hit)
}
