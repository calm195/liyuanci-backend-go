package app

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/redis/contentcache"
	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/execution/durable"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

// TestPostgresWishCandidates 对照真实 Redis 与资格复核，覆盖能力分组、补位和晚到写入。
func TestPostgresWishCandidates(t *testing.T) {
	addr := testconfig.Value("whisper_redis_test_address")
	if addr == "" {
		t.Skip("需要隔离 Redis")
	}
	f := testBox(t)
	prepareQueuedBox(t, &f, 1, time.Hour)
	w, codec, _ := perfService(t, f)
	client := redis.NewClient(&redis.Options{Addr: addr, ContextTimeoutEnabled: true, PoolSize: 128})
	t.Cleanup(func() { _ = client.Close() })
	cache := contentcache.NewPublic(client, time.Minute, "integration", true, zap.NewNop())
	w.SetCandidateCache(cache)
	base := contentquery.WithBatch(t.Context())
	box := command.WithTaskBoxCapability(base, true)
	newer := command.WithTaskBoxReadV2(box)
	read := func(c context.Context, q wish.Query, expected string, n int) {
		t.Helper()
		ctx, trace := contentquery.TraceCache(c)
		page, e := w.List(ctx, "", q)
		if e != nil || trace.Outcome() != expected || len(page.Items) != n {
			t.Fatalf("期望 %s/%d 实际 %s/%d %v", expected, n, trace.Outcome(), len(page.Items), e)
		}
	}
	q := wish.Query{Limit: 20}
	for i, ctx := range []context.Context{base, box, newer} {
		n := 1 + min(i, 1)
		read(ctx, q, "miss", n)
		read(ctx, q, "hit", n)
	}
	read(command.WithTaskBoxPauses(newer, command.TaskBoxPauses{PauseReads: true}), q, "bypass", 1)
	read(newer, wish.Query{Limit: 20, Campus: "wushan"}, "bypass", 2)
	if e := f.db.Exec("UPDATE public.wishes SET published_at=published_at-interval '1 second' WHERE id=?", f.wish).Error; e != nil {
		t.Fatal(e)
	}
	read(newer, q, "stale", 2)
	read(newer, q, "hit", 2)
	cache.Invalidate(base, contentquery.WishListKey)
	read(newer, q, "miss", 2)
	if e := f.db.Exec("UPDATE public.wishes SET operational_hidden=true WHERE id=?", f.wish).Error; e != nil {
		t.Fatal(e)
	}
	read(newer, q, "stale", 1)
	read(newer, q, "hit", 1)
	cache.Invalidate(base, contentquery.WishListKey)
	const key = "time-box-v2"
	first, finish := cache.BeginWish(base, key, false)
	sample := []contentquery.Candidate{{ID: uuid.NewString(), At: time.Now()}}
	first.Set(base, key, sample)
	cache.Invalidate(base, contentquery.WishListKey)
	finish(true)
	read(newer, q, "miss", 1)
	cache.Invalidate(base, contentquery.WishListKey)
	// 同代次跨实例晚到写不能覆盖已经刷新过的候选。
	late, doneLate := cache.BeginWish(base, key, false)
	late.Set(base, key, sample)
	other := contentcache.NewPublic(client, time.Minute, "integration", true, zap.NewNop())
	fresh, doneFresh := other.BeginWish(base, key, false)
	fresh.Set(base, key, []contentquery.Candidate{})
	doneFresh(true)
	doneLate(true)
	check, doneCheck := cache.BeginWish(base, key, false)
	if rows, ok := check.Get(base, key); !ok || len(rows) != 0 {
		t.Fatal("同代次旧写覆盖了新候选")
	}
	doneCheck(true)
	cache.Invalidate(base, contentquery.WishListKey)
	// 分别计算三种键的可用命中率，不在九千次请求间复用权限快照。
	for round := range 3 {
		for i, ctx := range []context.Context{base, box, newer} {
			read(ctx, q, "miss", 1)
			hits := 0
			for range 1000 {
				c, trace := contentquery.TraceCache(ctx)
				p, e := w.List(c, "", q)
				if e != nil || len(p.Items) != 1 {
					t.Fatal(e)
				}
				if trace.Outcome() == "hit" {
					hits++
				}
			}
			t.Logf("第 %d 轮能力 %d 命中 %d/1000", round+1, i, hits)
			if hits < 950 {
				t.Fatal("热态命中率不足")
			}
		}
		cache.Invalidate(base, contentquery.WishListKey)
	}
	const concurrency = 100
	warmWishRedisPool(t, client, concurrency)
	for round := range 3 {
		for _, key := range []string{"time-legacy", "time-box", "time-box-v2"} {
			// 每轮复用真实 Redis，但隔离上一轮超时触发的进程内短暂绕过。
			burst := contentcache.NewPublic(client, time.Minute, "integration", true, zap.NewNop())
			burst.Invalidate(base, contentquery.WishListKey)
			var wg sync.WaitGroup
			start := make(chan struct{})
			var cold, skipped atomic.Int64
			for range concurrency {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					local, done := burst.BeginWish(base, key, false)
					defer done(true)
					if local == nil {
						skipped.Add(1)
						return
					}
					if _, ok := local.Get(base, key); !ok {
						cold.Add(1)
						local.Set(base, key, sample)
					}
				}()
			}
			close(start)
			wg.Wait()
			t.Logf("第 %d 轮 %s 同键并发 %d 次，刷新 %d，绕过 %d", round+1, key, concurrency, cold.Load(), skipped.Load())
			if cold.Load() != 1 {
				t.Fatal("并发刷新未合并")
			}
			// 计数发生在提交之前，另从独立实例回读，确认唯一刷新确实写入。
			probe, finishProbe := other.BeginWish(base, key, false)
			if probe == nil {
				t.Fatal("并发刷新后无法读取候选")
			}
			rows, hit := probe.Get(base, key)
			finishProbe(true)
			if !hit || len(rows) != 1 || rows[0].ID != sample[0].ID {
				t.Fatal("并发刷新后未命中写入的候选")
			}
		}
	}

	// 从真实空页开始，由异步审核提交使旧空结果立即失效。
	if e := f.db.Exec("UPDATE public.wishes SET operational_hidden=true WHERE state='published'").Error; e != nil {
		t.Fatal(e)
	}
	cache.Invalidate(base, contentquery.WishListKey)
	read(newer, q, "miss", 0)
	read(newer, q, "hit", 0)
	row, e := w.Create(base, f.student, uuid.NewString(), "", wish.ContentInput{Category: "help", Campus: "wushan", Body: "希望一起读书"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.SubmitForPublication(base, f.student, uuid.NewString(), "", row.ID, row.Version, row.ContentVersion); e != nil {
		t.Fatal(e)
	}
	worker, e := moderation.NewWorker(f.db, zap.NewNop(), codec, publishingFixtureAdapter{}, moderation.WorkerConfig{
		WishChanged:     func(ctx context.Context) { cache.Invalidate(ctx, contentquery.WishListKey) },
		AnalysisTimeout: time.Second,
		Consumer:        durable.ConsumerConfig{Timeout: 5 * time.Second, LockTimeout: time.Second, RetryDelay: time.Minute, MaxAttempts: 3},
	})
	if e != nil {
		t.Fatal(e)
	}
	if result, e := worker.ProcessNext(base); e != nil || !result.Applied {
		t.Fatal("异步上架失败", e)
	}
	read(newer, q, "miss", 1)
	read(newer, q, "hit", 1)
	canceled, cancel := context.WithCancel(base)
	cancel()
	cache.Invalidate(canceled, contentquery.WishListKey)
	read(newer, q, "error", 1)
	time.Sleep(1100 * time.Millisecond)
	read(newer, q, "miss", 1)
	if e = client.Close(); e != nil {
		t.Fatal(e)
	}
	read(newer, q, "error", 1)
	read(newer, q, "error", 1)
}

// warmWishRedisPool 持有不同连接直到全部完成握手，再归还连接池。
// 只预热连接，不预填候选，避免把并发建连耗时计入冷读的 10ms 预算。
func warmWishRedisPool(t *testing.T, client *redis.Client, count int) {
	t.Helper()
	for range count {
		conn := client.Conn()
		defer conn.Close()
		if err := conn.Ping(t.Context()).Err(); err != nil {
			t.Fatalf("预热候选缓存连接失败：%v", err)
		}
	}
}
