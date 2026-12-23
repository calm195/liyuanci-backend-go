package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/execution/durable"
	"github.com/calm195/liyuanci-backend-go/internal/execution/workrunner"
	"github.com/calm195/liyuanci-backend-go/internal/modules/chat"
	"github.com/calm195/liyuanci-backend-go/internal/modules/matchmaking"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/privacy"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// TestPostgresQueuePerformance 用真实事务和双实例验证首条损坏时的退避及后续分流。
func TestPostgresQueuePerformance(t *testing.T) {
	f := testBox(t)
	_, ids := prepareQueuedBox(t, &f, 101, time.Hour)
	var first entity.TaskBoxEntry
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(f.db.Take(&first, "id=?", ids[0]).Error)
	must(f.db.Exec("UPDATE public.task_box_entries SET payload='{}' WHERE id=?", first.ID).Error)
	log := zap.NewNop()
	codec, err := securedata.New(local.Keys{Key: bytes.Repeat([]byte{71}, 32), Logger: log}, log)
	must(err)
	worker := moderation.TaskBoxScreening{DB: f.db, Codec: codec, Retry: durable.ConsumerConfig{MaxAttempts: 2, RetryDelay: time.Minute}}
	sample := func() queueSample {
		rows, err := readQueues(t.Context(), f.db)
		must(err)
		for _, q := range rows {
			if q.Kind == "box_screen" {
				return q
			}
		}
		return queueSample{}
	}
	if q := sample(); q.Due != 101 {
		t.Fatal(q)
	}
	if _, e := worker.ProcessNext(t.Context()); e == nil {
		t.Fatal("损坏载荷被接受")
	}
	if q := sample(); q.Future != 1 || q.Due != 100 {
		t.Fatal(q)
	}
	start := time.Now()
	var runners []*workrunner.Worker
	for range 2 {
		w, e := workrunner.OpenBatch(t.Context(), worker, log, time.Second, 5*time.Second, 8)
		must(e)
		defer w.Close()
		runners = append(runners, w)
	}
	for sample().Due > 0 && time.Since(start) < 30*time.Second {
		time.Sleep(50 * time.Millisecond)
	}
	for _, runner := range runners {
		must(runner.Close())
	}
	var count int64
	must(f.db.Model(&entity.TaskBoxEntry{}).Where("id IN ? AND status='approved' AND visible_from>clock_timestamp()", ids).Count(&count).Error)
	if count != 100 || !f.perfRead(t.Context(), 1, nil).valid {
		t.Fatal("未按时排空或提前披露", count)
	}
	t.Logf("双实例筛查 %d 条耗时 %s", count, time.Since(start))
	must(f.db.Exec("UPDATE public.task_box_entries SET screen_next_at=clock_timestamp() WHERE id=?", first.ID).Error)
	_, _ = worker.ProcessNext(t.Context())
	if q := sample(); q.Attention != 1 || q.Due != 0 {
		t.Fatal(q)
	}
	service, _, _ := perfService(t, f)
	req := wish.BoxRequest{Op: "retry_screen", Token: f.reviewer, ID: first.ID, Method: "POST", Path: "/internal/task-box/retry", Key: uuid.NewString()}
	in := wish.BoxInput{ExpectedRevision: first.Revision, Reason: "核对原始载荷后重试"}
	in.ExpectedVersion = first.Version
	retry := func(token string) error {
		r := req
		r.Token = token
		_, e := service.BoxWrite(command.WithTaskBoxCapability(t.Context(), true), r, in)
		return e
	}
	if retry(f.reviewer) == nil {
		t.Fatal("损坏载荷不能重新排队")
	}
	must(f.db.Exec("UPDATE public.task_box_entries SET payload=? WHERE id=? AND revision=? AND version=? AND screen_attention", string(first.Payload), first.ID, first.Revision, first.Version).Error)
	if retry(f.admin) == nil {
		t.Fatal("配置岗位越权重试")
	}
	in.ExpectedRevision++
	if retry(f.reviewer) == nil {
		t.Fatal("过期版本重新排队")
	}
	in.ExpectedRevision--
	must(retry(f.reviewer))
	must(retry(f.reviewer))
	must(f.db.Model(&entity.TaskBoxLog{}).Where("entry_id=? AND action='retry_screen'", first.ID).Count(&count).Error)
	if count != 1 {
		t.Fatal("异常恢复未单次审计", count)
	}
	result, e := worker.ProcessNext(t.Context())
	if e != nil || !result.Applied {
		t.Fatal("修复后未成功分流", e)
	}
	if q := sample(); q != (queueSample{}) {
		t.Fatal(q)
	}
}

// TestPostgresReviewPerformance 经真实命令、加密与词库创建普通审核突发，核对每项发布与消费回执。
func TestPostgresReviewPerformance(t *testing.T) {
	f := testBox(t)
	service, codec, _ := perfService(t, f)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const total = 1000
	ids := make([]string, total+1)
	for i := range ids {
		row, e := service.Create(t.Context(), f.student, uuid.NewString(), "", wish.ContentInput{Category: "help", Campus: "wushan", Body: "希望一起读书"})
		must(e)
		_, e = service.SubmitForPublication(t.Context(), f.student, uuid.NewString(), "", row.ID, row.Version, row.ContentVersion)
		must(e)
		ids[i] = row.ID
	}
	var first entity.WishVersion
	must(f.db.Take(&first, "wish_id=?", ids[0]).Error)
	must(f.db.Exec("UPDATE public.wish_versions SET body_cipher='{}' WHERE wish_id=?", ids[0]).Error)
	log := zap.NewNop()
	worker, e := moderation.NewWorker(f.db, log, codec, publishingFixtureAdapter{}, moderation.WorkerConfig{
		AnalysisTimeout: time.Second, Consumer: durable.ConsumerConfig{Timeout: 5 * time.Second, LockTimeout: time.Second, RetryDelay: 3 * time.Minute, MaxAttempts: 2}})
	must(e)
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
	if q := sample(); q.Due != total+1 {
		t.Fatal(q)
	}
	_, _ = worker.ProcessNext(t.Context())
	if q := sample(); q.Future != 1 || q.Due != total {
		t.Fatal("首条未进入退避", q)
	}
	start := time.Now()
	runner, e := workrunner.OpenBatch(t.Context(), worker, log, time.Second, 15*time.Second, 8)
	must(e)
	defer runner.Close()
	for sample().Due > 0 && time.Since(start) < 120*time.Second {
		time.Sleep(200 * time.Millisecond)
	}
	must(runner.Close())
	var count int64
	must(f.db.Raw(`SELECT count(DISTINCT w.id) FROM public.wishes w
 JOIN public.wish_versions v ON v.wish_id=w.id AND v.content_version=w.current_content_version
 JOIN public.work_items i ON i.target_id=v.review_task_id AND i.kind='wish_review' AND i.status='completed'
 JOIN public.consumer_receipts r ON r.consumer_kind='wish_review.scan' AND r.operation_id=i.operation_id
 WHERE w.id IN ? AND w.state='published'`, ids).Scan(&count).Error)
	if q := sample(); q.Future != 1 || q.Due != 0 || count != total || time.Since(start) > 120*time.Second {
		t.Fatal("排空或对账失败", q, count)
	}
	t.Logf("单实例 %d 条完成并核对回执耗时 %s", count, time.Since(start))
	must(f.db.Exec("UPDATE public.work_items SET next_at=clock_timestamp() WHERE target_id=?", first.ReviewTaskID).Error)
	_, _ = worker.ProcessNext(t.Context())
	if q := sample(); q.Attention != 1 || q.Due != 0 {
		t.Fatal(q)
	}
}

// TestPostgresReviewRecovery 在一批待审项上先断开共享依赖，再并发恢复。
// 共享失败不能耗尽单条重试额度，重复分析不能重复落库。
func TestPostgresReviewRecovery(t *testing.T) {
	f := testBox(t)
	service, codec, _ := perfService(t, f)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for range 100 {
		row, e := service.Create(t.Context(), f.student, uuid.NewString(), "", wish.ContentInput{Category: "help", Campus: "wushan", Body: "读书"})
		must(e)
		_, e = service.SubmitForPublication(t.Context(), f.student, uuid.NewString(), "", row.ID, 1, 1)
		must(e)
	}
	log := zap.NewNop()
	newWorker := func(codec *securedata.Codec) *moderation.Worker {
		worker, e := moderation.NewWorker(f.db, log, codec, publishingFixtureAdapter{}, moderation.WorkerConfig{
			AnalysisTimeout: time.Second, Consumer: durable.ConsumerConfig{Timeout: 5 * time.Second, LockTimeout: time.Second, RetryDelay: time.Minute, MaxAttempts: 2},
		})
		must(e)
		return worker
	}
	failed := func(w *moderation.Worker) {
		t.Helper()
		if r, e := w.ProcessNext(t.Context()); e == nil || r.Applied {
			t.Fatal("共享故障未阻止消费")
		}
		var pending int64
		must(f.db.Table("public.work_items").Where("kind='wish_review' AND status='pending' AND attempts=0").Count(&pending).Error)
		if pending != 100 {
			t.Fatal("共享故障消耗重试次数", pending)
		}
	}
	var head entity.WordlistHead
	must(f.db.Where("kind='crisis'").Take(&head).Error)
	must(f.db.Exec("UPDATE public.wordlist_heads SET effective_id=NULL WHERE kind='crisis'").Error)
	failed(newWorker(codec))
	must(f.db.Exec("UPDATE public.wordlist_heads SET effective_id=? WHERE kind='crisis'", head.EffectiveID).Error)
	offline, e := securedata.New(local.Keys{Key: bytes.Repeat([]byte{72}, 32), Logger: log}, log)
	must(e)
	failed(newWorker(offline))
	start := time.Now()
	var runners []*workrunner.Worker
	for range 2 {
		runner, e := workrunner.OpenBatch(t.Context(), newWorker(codec), log, time.Second, 15*time.Second, 8)
		must(e)
		defer runner.Close()
		runners = append(runners, runner)
	}
	for time.Since(start) < 60*time.Second {
		var pending int64
		must(f.db.Table("public.work_items").Where("kind='wish_review' AND status<>'completed'").Count(&pending).Error)
		if pending == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, r := range runners {
		must(r.Close())
	}
	var count int64
	must(f.db.Raw(`SELECT count(*) FROM public.work_items i JOIN public.consumer_receipts r
 ON r.consumer_kind='wish_review.scan' AND r.operation_id=i.operation_id
 WHERE i.kind='wish_review' AND i.status='completed' AND i.attempts=1`).Scan(&count).Error)
	if count != 100 {
		t.Fatal("恢复后成功回执不符", count)
	}
	t.Logf("共享故障恢复后双实例处理 %d 条耗时 %s", count, time.Since(start))
}

// TestPostgresReviewNeighbors 在普通审核仍有积压时核验同库关怀、提醒、配对预览及注销均有推进。
func TestPostgresReviewNeighbors(t *testing.T) {
	f := testBox(t)
	ctx := t.Context()
	w, codec, cfg := perfService(t, f)
	log := zap.NewNop()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	event, ids := prepareQueuedBox(t, &f, 1, 2*time.Second)
	var current entity.Wish
	must(f.db.Take(&current, "id=?", f.wish).Error)
	body := fmt.Sprintf(`{"kind":"运动","body":"测试词crisis","expected_post_version":%d,"expected_task_box_event_version":2}`, current.Version)
	f.perfWrite(t, f.student, "POST", "wishes/"+f.wish+"/task-box-tasks", confirmedBoxTask(body), 202)
	f.screen(t)
	// 只验证配对工作从等待进入可查看预览。多人配对结果及并发确认另有专项。
	matches, err := matchmaking.New(f.db, log, codec, matchmaking.Config{
		Command:   cfg,
		Grades:    func(context.Context) []string { return []string{"undergraduate_3"} },
		CheckText: func(context.Context, *gorm.DB, string) error { return nil },
	})
	must(err)
	now := time.Now().UTC().Truncate(time.Second)
	activity, err := matches.SaveActivity(ctx, f.super, uuid.NewString(), "", "", matchmaking.ActivityInput{
		Title: "合成冬日相遇", Description: "相邻职责验证", Campuses: []string{"wushan", "university_town"},
		RegistrationOpensAt: now.Add(-2 * time.Hour), RegistrationClosesAt: now.Add(time.Hour),
		ResultsAt: now.Add(2 * time.Hour), StartsAt: now.Add(3 * time.Hour), EndsAt: now.Add(96 * time.Hour), Days: 3,
	})
	must(err)
	_, err = matches.ActivityCommand(ctx, f.super, uuid.NewString(), "", activity.ID, "publish", matchmaking.VersionInput{ExpectedVersion: 1})
	must(err)
	must(f.db.Model(&entity.MatchmakingActivity{}).Where("id=?", activity.ID).Update("registration_closes_at", now.Add(-time.Minute)).Error)
	job, err := matches.CreateAutoJob(ctx, f.super, uuid.NewString(), "", activity.ID, matchmaking.VersionInput{ExpectedVersion: 2})
	must(err)
	dir := filepath.Join(t.TempDir(), "journal")
	must(os.Mkdir(dir, 0700))
	journal, err := privacy.NewFileJournal(filepath.Join(dir, "deletions.json"), codec, log)
	must(err)
	cleanup, err := privacy.New(f.db, journal, codec, log, privacy.Config{
		Command: cfg, Key: bytes.Repeat([]byte{80}, 32), ReceiptTTL: time.Hour, RetryDelay: time.Second,
	})
	must(err)
	deleted, err := cleanup.Request(ctx, f.newSender(t), uuid.NewString(), "mixed_delete",
		privacy.DeletionInput{Confirmation: "delete_account", ExpectedVersion: 1})
	must(err)
	for range 300 {
		row, e := w.Create(ctx, f.student, uuid.NewString(), "", wish.ContentInput{Category: "help", Campus: "wushan", Body: "合成文本"})
		must(e)
		_, e = w.SubmitForPublication(ctx, f.student, uuid.NewString(), "", row.ID, row.Version, row.ContentVersion)
		must(e)
	}
	f.open(t, event)
	config := durable.ConsumerConfig{Timeout: 8 * time.Second, LockTimeout: time.Second, RetryDelay: time.Second, MaxAttempts: 3}
	review, err := moderation.NewWorker(f.db, log, codec, publishingFixtureAdapter{}, moderation.WorkerConfig{
		AnalysisTimeout: time.Second, Consumer: config,
		Care: &moderation.CareResources{Version: "1", Source: "合成", VerifiedAt: "2026-12-01", Hotline24Hours: "合成", Appointment: "合成", Notice: "合成"},
	})
	must(err)
	pair, err := matchmaking.NewAutoWorker(f.db, log, codec, config)
	must(err)
	due := func() int64 {
		rows, e := readQueues(ctx, f.db)
		must(e)
		for _, q := range rows {
			if q.Kind == "wish_review" {
				return q.Due
			}
		}
		return 0
	}
	if due() != 300 {
		t.Fatal("积压准备失败")
	}
	runner, err := workrunner.OpenBatch(ctx, review, log, time.Second, 15*time.Second, 8)
	must(err)
	defer runner.Close()
	for _, scanner := range []workrunner.Scanner{pair, chat.TaskBoxNoticeWorker{DB: f.db}} {
		side, e := workrunner.OpenDatabase(ctx, scanner, log, time.Second, 15*time.Second)
		must(e)
		defer side.Close()
	}
	stopCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- cleanup.Run(stopCtx, "account", time.Second) }()
	defer func() {
		cancel()
		if e := <-done; e != nil && !errors.Is(e, context.Canceled) {
			t.Error(e)
		}
	}()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var notes, care int64
		must(f.db.Model(&entity.Notification{}).Where("type='task_box_opened' AND target_ref=?", ids[0]).Count(&notes).Error)
		must(f.db.Model(&entity.Notification{}).Where("type='crisis_care'").Count(&care).Error)
		preview, e := matches.ReadAutoJob(ctx, f.super, "", activity.ID, job.ID)
		must(e)
		status, e := cleanup.Status(ctx, "mixed_delete", deleted.Receipt)
		must(e)
		left := due()
		if left == 0 {
			t.Fatalf("清空前无推进，提醒 %d 关怀 %d 配对 %s 注销 %s", notes, care, preview.Status, status.Status)
		}
		if left < 300 && notes == 1 && care == 1 && preview.Status == "ready" && status.Status == "completed" {
			t.Logf("提醒、关怀、配对预览、注销完成，待审核余量 %d", left)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("相邻职责超时")
}
