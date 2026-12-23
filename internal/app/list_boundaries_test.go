package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

type listCache struct{ rows []contentquery.Candidate }

func (c *listCache) Get(context.Context, string) ([]contentquery.Candidate, bool) {
	return c.rows, true
}

func (c *listCache) Set(_ context.Context, _ string, rows []contentquery.Candidate) { c.rows = rows }

func sameList[T any](t *testing.T, ctx context.Context, read func(context.Context) (T, error)) T {
	t.Helper()
	expected, oldErr := read(ctx)
	actual, err := read(contentquery.WithBatch(ctx))
	first, e1 := json.Marshal(expected)
	second, e2 := json.Marshal(actual)
	if oldErr != nil || err != nil || e1 != nil || e2 != nil || !bytes.Equal(first, second) {
		t.Fatalf("列表两路径响应不同或失败，旧 %v 新 %v", oldErr, err)
	}
	return actual
}

// TestPostgresListBoundaries 用跨版本游标、失效缓存、两批连续不可见内容和同标识异类数据复核权限边界。
func TestPostgresListBoundaries(t *testing.T) {
	f := testBox(t)
	w, codec, cfg := perfService(t, f)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	key := bytes.Repeat([]byte{45}, 32)
	posts, err := whisper.NewService(f.db, zap.NewNop(), codec, candidateAdapter{}, candidateAdapter{}, nil, whisper.Config{Command: cfg, Enabled: true, CursorKey: key, ReceiptKey: key})
	must(err)
	seed, e := os.ReadFile("testdata/hashtags.sql")
	must(e)
	for i := 1; i <= 122; i++ {
		must(f.db.Exec(strings.ReplaceAll(string(seed), "dc020043", fmt.Sprintf("%08x", i))).Error)
	}
	ctx := command.WithCommentExperience(contentquery.WithTopicsCapability(t.Context(), true))
	ctx = whisper.WithMediaProjection(contentquery.WithNoticeVersion(ctx, true))
	const visible = "dc020043-0000-4000-8000-000000000011"
	_, e = w.SetSupport(ctx, f.student, "", visible, true)
	must(e)
	_, e = posts.SetHug(ctx, f.student, uuid.NewString(), "", visible, whisper.HugInput{ExpectedPostVersion: 1, Active: true})
	must(e)
	db, e := f.db.DB()
	must(e)
	maxOpen := db.Stats().MaxOpenConnections
	db.SetMaxOpenConns(1)
	defer db.SetMaxOpenConns(maxOpen)
	for _, sort := range []string{"", contentquery.SortHot, wish.SortSupport} {
		q := wish.Query{ViewerToken: f.student, Sort: sort, Limit: 20}
		var all []string
		seen := map[string]bool{}
		for {
			page := sameList(t, ctx, func(ctx context.Context) (wish.PublicPage, error) { return w.List(ctx, "", q) })
			for _, it := range page.Items {
				if seen[it.ID] {
					t.Fatal("翻页重复")
				}
				seen[it.ID] = true
				all = append(all, it.ID)
				if it.ID == visible && (!it.Support.Supported || it.Support.SupportCount != 1) {
					t.Fatal("本人支持状态不一致")
				}
			}
			if page.NextCursor == nil {
				break
			}
			q.Cursor = *page.NextCursor
		}
		if len(all) != 123 {
			t.Fatal("列表漏项", len(all))
		}
	}
	for _, n := range []int{1, 50} {
		read := func(ctx context.Context) (any, error) {
			return posts.ListPosts(ctx, f.student, "", false, whisper.Query{Limit: n})
		}
		sameList(t, ctx, read)
	}
	// 绑定旧候选之后添加屏障。不能使用心愿的限制屏蔽同标识的悄悄话。
	cache := &listCache{rows: []contentquery.Candidate{{ID: visible}, {ID: "0000007a-0000-4000-8000-000000000011"}}}
	must(f.db.Exec(`INSERT INTO public.privacy_holds(id,target_kind,target_id,hold_epoch,required_content_version)
 SELECT gen_random_uuid(),'wish',id,1,1 FROM public.wishes WHERE left(id::text,8) BETWEEN '0000000b' AND '0000007a'`).Error)
	q := wish.Query{Limit: 20}
	old, e := w.List(ctx, "", q)
	must(e)
	w.SetCandidateCache(cache)
	traced, trace := contentquery.TraceCache(contentquery.WithBatch(ctx))
	fresh, e := w.List(traced, "", q)
	must(e)
	a, _ := json.Marshal(old)
	b, _ := json.Marshal(fresh)
	if trace.Outcome() != "stale" || !bytes.Equal(a, b) || len(fresh.Items) != 11 || fresh.NextCursor != nil {
		t.Fatal("失效补位失败", trace.Outcome(), len(fresh.Items))
	}
	w.SetCandidateCache(nil)
	stories := sameList(t, ctx, func(ctx context.Context) (wish.PublicPage, error) { return w.Stories(ctx, "", "", 50) })
	if len(stories.Items) != 11 {
		t.Fatal("父愿隐私屏障失效")
	}
	must(f.db.Exec("UPDATE public.whisper_post_versions SET school_related=true WHERE post_id=?", visible).Error)
	postsPage := sameList(t, ctx, func(ctx context.Context) (any, error) {
		return posts.ListPosts(ctx, f.student, "", false, whisper.Query{Limit: 50, Sort: contentquery.SortHot})
	})
	first := postsPage.(whisper.Page[whisper.PublicPost]).Items[0]
	if first.ID != visible || first.HugCount != 1 || first.MyHug == nil || !first.MyHug.Active || first.NoticeText == nil {
		t.Fatal("抱抱、本人状态或涉校提示丢失")
	}
	if _, e = w.List(contentquery.WithBatch(ctx), "", wish.Query{Limit: 101}); !errors.Is(e, command.ErrInvalid) {
		t.Fatal("超限页未拒绝")
	}
	if _, e = posts.ListPosts(contentquery.WithBatch(ctx), "bad-session", "", false, whisper.Query{Limit: 1}); !errors.Is(e, command.ErrUnauthenticated) {
		t.Fatal("错误令牌不能降级", e)
	}
}

// TestPostgresOwnerPageVisibility 用真正已审核的申请验证多条未读、运营隐藏、删除屏障及动态失效。
func TestPostgresOwnerPageVisibility(t *testing.T) {
	f := testBox(t)
	w, _, _ := perfService(t, f)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := command.WithCommentExperience(command.WithTaskBoxReadV2(command.WithTaskBoxCapability(contentquery.WithTopicsCapability(t.Context(), true), true)))
	target, e := w.Create(ctx, f.student, uuid.NewString(), "", wish.ContentInput{Category: "help", Campus: "wushan", Body: "希望一起读书"})
	must(e)
	_, e = w.SubmitForPublication(ctx, f.student, uuid.NewString(), "", target.ID, 1, 1)
	must(e)
	f.scanWish(t)
	for _, token := range []string{f.owner, f.newSender(t)} {
		_, e = w.Apply(ctx, token, uuid.NewString(), "", target.ID, wish.ApplicationInput{Message: "我来帮忙", WishContentVersion: 1})
		must(e)
		f.scanWish(t)
	}
	read := func(ctx context.Context) (wish.OwnPage, error) {
		return w.Own(ctx, f.student, "", wish.Query{Limit: 100})
	}
	owner := sameList(t, ctx, read)
	if len(owner.Items) != 1 || owner.Items[0].UnreadApplicationCount != 2 {
		t.Fatal("未读申请未正确聚合")
	}
	must(f.db.Exec("UPDATE public.wishes SET operational_hidden=true WHERE id=?", target.ID).Error)
	owner = sameList(t, ctx, read)
	if !owner.Items[0].LimitedRevision {
		t.Fatal("隐藏愿已有有效申请，必须限制改稿")
	}
	q := wish.ApplicationQuery{Limit: 100}
	readApps := func(ctx context.Context) (wish.ApplicationPage, error) { return w.OwnApplications(ctx, f.owner, "", q) }
	apps := sameList(t, ctx, readApps)
	if len(apps.Items) != 1 || apps.Items[0].WishTitle == "" || apps.Items[0].Status != "active" {
		t.Fatal("运营隐藏不影响有效申请的已审标题")
	}
	must(f.db.Exec("INSERT INTO public.privacy_holds(id,target_kind,target_id,hold_epoch,required_content_version) VALUES(?,'wish',?,1,1)", uuid.NewString(), target.ID).Error)
	q.Status = "invalidated"
	apps = sameList(t, ctx, readApps)
	if len(apps.Items) != 1 || apps.Items[0].WishTitle != "" || apps.Items[0].Message != nil {
		t.Fatal("屏障后不得交付标题或留言")
	}
	owner = sameList(t, ctx, read)
	if owner.Items[0].UnreadApplicationCount != 0 || owner.Items[0].OwnContent != nil {
		t.Fatal("屏障后误计未读或交付正文")
	}
}
