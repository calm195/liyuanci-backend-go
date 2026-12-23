package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

// 只在隔离库扩充计数样本。正文密文绑定投递 ID，复制行一律排在真实投递之后且不参与解密。
func TestPostgresAdminPerformance(t *testing.T) {
	f := testBox(t)
	event, _ := prepareQueuedBox(t, &f, 2, time.Hour)
	addReviewWishes(t, &f, event, 19)
	if e := f.db.Exec("UPDATE public.task_box_entries SET screening='clear', created_at=now() WHERE type='task'").Error; e != nil {
		t.Fatal(e)
	}
	w, _, _ := perfService(t, f)
	pool, e := f.db.DB()
	if e != nil {
		t.Fatal(e)
	}
	pool.SetMaxOpenConns(1)
	ctx := command.WithTaskBoxCapability(t.Context(), true)
	req := wish.BoxRequest{Token: f.reviewer, Op: "reviews", Page: 1, Size: 20}
	compare := func(want int, n int) {
		t.Helper()
		var ref string
		for _, c := range []context.Context{ctx, contentquery.WithBatch(ctx)} {
			times := make([]time.Duration, n)
			for i := range times {
				start := time.Now()
				out, err := w.BoxRead(c, req)
				times[i] = time.Since(start)
				if err != nil {
					t.Fatal("复核", err)
				}
				raw, err := json.Marshal(out)
				var page struct {
					Total int
					Items []json.RawMessage
				}
				if err != nil || json.Unmarshal(raw, &page) != nil || page.Total != want || req.CountOnly && len(page.Items) != 0 {
					t.Fatal("计数错误", page.Total, want)
				}
				if ref != "" && ref != string(raw) {
					t.Fatal("复核结果或排序漂移")
				}
				ref = string(raw)
			}
			slices.Sort(times)
			t.Logf("review rows=%d count_only=%t batch=%t n=%d p95=%s", want, req.CountOnly, contentquery.BatchEnabled(c), n, times[(95*n+99)/100-1])
		}
	}
	compare(21, 1)
	// 同时出现两个方向的屏蔽仍然只排除一次。解除后应恢复原先的总数及顺序。
	for _, pair := range []string{"w.owner_id,e.author_id", "e.author_id,w.owner_id"} {
		if e := f.db.Exec("INSERT INTO public.blocks(owner_id,target_id) SELECT "+pair+" FROM public.wishes w JOIN public.task_box_entries e ON w.id=e.wish_id WHERE w.id=?", f.wish).Error; e != nil {
			t.Fatal(e)
		}
		compare(20, 1)
	}
	if e := f.db.Exec("DELETE FROM public.blocks WHERE owner_id=(SELECT owner_id FROM public.wishes WHERE id=?) OR target_id=(SELECT owner_id FROM public.wishes WHERE id=?)", f.wish, f.wish).Error; e != nil {
		t.Fatal(e)
	}
	if e := f.db.Exec("UPDATE public.wishes SET operational_hidden=true WHERE task_box_event_id=?", event).Error; e != nil {
		t.Fatal(e)
	}
	compare(0, 1)
	if e := f.db.Exec("UPDATE public.wishes SET operational_hidden=false WHERE task_box_event_id=? AND id<>?", event, f.wish).Error; e != nil {
		t.Fatal(e)
	}
	compare(20, 1)
	if e := f.db.Exec("UPDATE public.wishes SET operational_hidden=false WHERE id=?", f.wish).Error; e != nil {
		t.Fatal(e)
	}
	req.Page = 2
	compare(21, 1)
	req.Page = 9999
	compare(21, 1)
	req.Page = 1
	for _, token := range []string{f.admin, f.student, "", f.super} {
		req.Token = token
		_, a := w.BoxRead(ctx, req)
		_, b := w.BoxRead(contentquery.WithBatch(ctx), req)
		if !errors.Is(a, b) || token != f.super && b == nil {
			t.Fatal("授权不一致", a, b)
		}
	}
	req.Token = f.reviewer
	for _, n := range []int{1000, 100000} {
		res := f.db.Exec(`WITH src AS (SELECT *,row_number() OVER(ORDER BY id) AS seq FROM public.task_box_entries WHERE type='task' AND payload IS NOT NULL ORDER BY id LIMIT 21)
 INSERT INTO public.task_box_entries(id,wish_id,author_id,nickname_version,parent_version,type,kind,status,version,revision,receipt,created_at,screening)
 SELECT gen_random_uuid(),wish_id,author_id,nickname_version,parent_version,type,kind,status,version,revision,gen_random_uuid()::text,now()-interval '1 day',screening
 FROM src JOIN generate_series((SELECT count(*)::int FROM public.task_box_entries WHERE type='task')+1,?) i ON seq=(i%21)+1`, n)
		if res.Error != nil {
			t.Fatal(res.Error)
		}
		if e := f.db.Exec("ANALYZE public.task_box_entries").Error; e != nil {
			t.Fatal(e)
		}
		for _, only := range []bool{true, false} {
			req.CountOnly = only
			compare(n, 20)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.BoxRead(contentquery.WithBatch(canceled), req); err == nil {
		t.Fatal("取消后仍返回数据")
	}
	t.Run("跨批失效补位", testReviewFallback)
}

func addReviewWishes(t *testing.T, f *boxFixture, event string, count int) {
	t.Helper()
	for range count {
		f.owner = f.newSender(t)
		draft := fmt.Sprintf(`{"category":"task_box","title":"周末","body":"校园活动","campus":"wushan","task_box_event_id":%q,"expected_task_box_event_version":2}`, event)
		f.wish = f.perfWrite(t, f.owner, "POST", "wishes", draft, 201)
		f.perfWrite(t, f.owner, "POST", "wishes/"+f.wish+"/submit-review", `{"expected_version":1,"content_version":1,"publish_intent":true}`, 202)
		current := f.publish(t)
		body := fmt.Sprintf(`{"kind":"运动","body":"去操场","expected_post_version":%d,"expected_task_box_event_version":2}`, current.Version)
		f.perfWrite(t, f.newSender(t), "POST", "wishes/"+f.wish+"/task-box-tasks", confirmedBoxTask(body), 202)
	}

}

// 超过一批的失效题面必须按混合方向游标补位，整页相同时间戳不得漏行。
func testReviewFallback(t *testing.T) {
	f := testBox(t)
	event, _ := prepareQueuedBox(t, &f, 2, time.Hour)
	first := f.wish
	addReviewWishes(t, &f, event, 202)
	if e := f.db.Exec("UPDATE public.task_box_entries SET screening='clear',created_at=now() WHERE type='task'").Error; e != nil {
		t.Fatal(e)
	}
	w, _, _ := perfService(t, f)
	ctx := command.WithTaskBoxCapability(t.Context(), true)
	compare := func(page, total int) {
		t.Helper()
		req := wish.BoxRequest{Token: f.reviewer, Op: "reviews", Page: page, Size: 1}
		before, e := w.BoxRead(ctx, req)
		if e != nil {
			t.Fatal(e)
		}
		after, e := w.BoxRead(contentquery.WithBatch(ctx), req)
		a, ea := json.Marshal(before)
		b, eb := json.Marshal(after)
		var result struct{ Total int }
		if e != nil || ea != nil || eb != nil || string(a) != string(b) || json.Unmarshal(b, &result) != nil || result.Total != total {
			t.Fatal("批次补位错误", page, result.Total, e)
		}
	}
	compare(201, 204)
	if e := f.db.Exec("UPDATE public.wishes SET operational_hidden=true WHERE task_box_event_id=? AND id NOT IN (?,?)", event, first, f.wish).Error; e != nil {
		t.Fatal(e)
	}
	compare(1, 3)
	compare(3, 3)
	compare(4, 3)
}

func TestPostgresAdminSearch(t *testing.T) {
	f, w, _ := perfLists(t)
	svc, e := moderation.NewAdminWishContent(f.moderation, w)
	if e != nil {
		t.Fatal(e)
	}
	count := 0
	probe := func(*gorm.DB) { count++ }
	cb := f.db.Callback()
	const name = "test:admin_search"
	if e := cb.Row().After("gorm:row").Register(name, probe); e != nil {
		t.Fatal(e)
	}
	defer cb.Row().Remove(name)
	if e := cb.Query().After("gorm:query").Register(name, probe); e != nil {
		t.Fatal(e)
	}
	defer cb.Query().Remove(name)
	for _, kw := range []string{"读", "一起读书", " English ", "%", "_", " ", "不存在的匹配"} {
		for _, page := range []int{0, 1, 2, 99} {
			q := moderation.AdminContentQuery{Keyword: kw, Page: page, IncludeStats: true}
			count = 0
			started := time.Now()
			a, e := svc.List(t.Context(), f.super, "", q)
			before, elapsed := count, time.Since(started)
			count = 0
			started = time.Now()
			if e != nil {
				t.Fatal("原路径", e)
			}
			b, e := svc.List(contentquery.WithBatch(t.Context()), f.super, "", q)
			if page == 1 {
				t.Logf("搜索 %q 结果 %d SQL %d -> %d 耗时 %s -> %s", kw, len(a.Items), before, count, elapsed, time.Since(started))
				if kw == "读" && (len(a.Items) == 0 || count >= before) {
					t.Fatalf("代表性搜索未减少查询 %d -> %d", before, count)
				}
			}
			data, ea := json.Marshal(a)
			got, eb := json.Marshal(b)
			if e != nil || ea != nil || eb != nil || string(data) != string(got) {
				t.Fatal("搜索不一致", kw, page, e)
			}
		}
	}
}
