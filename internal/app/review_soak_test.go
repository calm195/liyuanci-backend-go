package app

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/execution/durable"
	"github.com/calm195/liyuanci-backend-go/internal/execution/workrunner"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

// TestPostgresReviewSoak 单独运行，按实际墙钟每十秒投递 77 条，最后十分钟逐分钟核对。
func TestPostgresReviewSoak(t *testing.T) {
	f := testBox(t)
	service, codec, _ := perfService(t, f)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	log := zap.NewNop()
	worker, e := moderation.NewWorker(f.db, log, codec, publishingFixtureAdapter{}, moderation.WorkerConfig{
		AnalysisTimeout: time.Second, Consumer: durable.ConsumerConfig{Timeout: 5 * time.Second, LockTimeout: time.Second, RetryDelay: time.Minute, MaxAttempts: 3}})
	must(e)
	startRunner := func() *workrunner.Worker {
		runner, e := workrunner.OpenBatch(t.Context(), worker, log, time.Second, 15*time.Second, 8)
		must(e)
		return runner
	}
	sample := func() queueSample {
		rows, e := readQueues(t.Context(), f.db)
		must(e)
		for _, r := range rows {
			if r.Kind == "wish_review" {
				return r
			}
		}
		return queueSample{}
	}
	if q := sample(); q.Due != 0 {
		t.Fatal(q)
	}
	runner := startRunner()
	defer func() { _ = runner.Close() }()
	sent := 0
	send := func() {
		row, e := service.Create(t.Context(), f.student, uuid.NewString(), "", wish.ContentInput{Category: "help", Campus: "wushan", Body: "希望一起读书"})
		must(e)
		_, e = service.SubmitForPublication(t.Context(), f.student, uuid.NewString(), "", row.ID, row.Version, row.ContentVersion)
		must(e)
		sent++
	}
	drain := func() {
		start := time.Now()
		for sample().Due > 0 && time.Since(start) < 30*time.Second {
			time.Sleep(100 * time.Millisecond)
		}
		if q := sample(); q.Due+q.Future+q.Attention+q.Leased > 0 || time.Since(start) > 30*time.Second {
			t.Fatal(q)
		}
		var completed int
		must(f.db.Raw(`SELECT count(DISTINCT w.id) FROM public.wishes w
 JOIN public.wish_versions v ON v.wish_id=w.id AND v.content_version=w.current_content_version
 JOIN public.work_items i ON i.target_id=v.review_task_id AND i.kind='wish_review' AND i.status='completed'
 JOIN public.consumer_receipts r ON r.consumer_kind='wish_review.scan' AND r.operation_id=i.operation_id
 WHERE w.state='published'`).Scan(&completed).Error)
		if completed != sent {
			t.Fatalf("送审 %d，完成 %d", sent, completed)
		}
		t.Logf("送审和核对回执 %d 条，停写排空 %s", sent, time.Since(start))
	}
	start := time.Now()
	var worst time.Duration
	for i := range 30 * 462 {
		at := start.Add(time.Duration(i) * 10 * time.Second / 77)
		time.Sleep(time.Until(at))
		worst = max(worst, time.Since(at))
		send()
		if (i+1)%462 == 0 {
			minute := (i + 1) / 462
			q := sample()
			t.Logf("第 %d 分钟到期 %d 最老 %.3f 秒", minute, q.Due, q.Oldest)
			if minute > 20 && q.Oldest > 5 {
				t.Fatal("最老等待超限")
			}
		}
	}
	t.Logf("最大投递调度偏差 %s", worst)
	drain()
	// 额外阶段独立测试停机一分钟，重启后持续注入相同速率。
	must(runner.Close())
	start = time.Now()
	for i := range 5 * 462 {
		time.Sleep(time.Until(start.Add(time.Duration(i) * 10 * time.Second / 77)))
		if i == 462 {
			q := sample()
			if q.Due != 462 {
				t.Fatal("暂停期间工作差额", q)
			}
			runner = startRunner()
		}
		send()
		if i%77 == 76 && i >= 4*462 && sample().Oldest > 5 {
			t.Fatal("恢复后等待超限")
		}
	}
	drain()
}
