package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/migration"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

type hashtagReadDeps struct{}

func (hashtagReadDeps) Load(context.Context) (whisper.CatalogSnapshot, error) {
	return whisper.CatalogSnapshot{}, nil
}
func (hashtagReadDeps) Reserve(context.Context, string, string) (string, error) {
	panic("只读列表不得预留写额度")
}
func (hashtagReadDeps) Release(context.Context, string) error {
	panic("只读列表不得释放写额度")
}

// TestPostgresHashtags 使用单应用账号及三个真实领域投影；公开样例均来自隔离数据库。
func TestPostgresHashtags(t *testing.T) {
	dsn := testconfig.Value("wish_lifecycle_test_dsn")
	if dsn == "" {
		t.Skip("需原生隔离 PostgreSQL")
	}
	ctx, log := context.Background(), zap.NewNop()
	db, _, _ := applicationDatabase(t, dsn)
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	exec := func(query string, args ...any) { t.Helper(); must(db.Exec(query, args...).Error) }
	fixture, e := os.ReadFile("testdata/hashtags.sql")
	must(e)
	exec(string(fixture))
	codec, e := securedata.New(unavailable{}, log)
	must(e)
	cmd := command.Config{Timeout: 8 * time.Second, LockTimeout: time.Second, ReceiptTTL: time.Hour, MaxAttempts: 2}
	key := bytes.Repeat([]byte{44}, 32)
	w, e := wish.NewService(db, log, codec, nil, wish.ServiceConfig{Command: cmd, ReceiptKey: key, MaxStoryBytes: 65536})
	must(e)
	p, e := whisper.NewService(db, log, codec, hashtagReadDeps{}, hashtagReadDeps{}, nil, whisper.Config{Command: cmd, Enabled: true, CursorKey: key, ReceiptKey: key})
	must(e)
	read := func(raw, cursor string, limit int) (wish.HashtagPage, error) {
		return w.Hashtags(ctx, "", "", raw, cursor, limit, p.ReadHashtagPost)
	}
	const target = "dc020043-0000-4000-8000-000000000011"
	const story = "dc020043-0000-4000-8000-000000000012"
	// 同一秒、跨来源同ID仍各占一个位置。重复词、全角井号归入相同集合。
	first, e := read("#校园联调", "", 1)
	must(e)
	if len(first.Items) != 1 || first.Items[0].Kind != "wish" || first.Items[0].ID != target || first.NextCursor == nil {
		t.Fatalf("首页不符：%+v", first)
	}
	second, e := read("＃校园联调", *first.NextCursor, 1)
	must(e)
	if len(second.Items) != 1 || second.Items[0].Kind != "whisper" || second.Items[0].ID != target || second.Items[0].AuthorLabel != "小鲤鱼" || second.NextCursor == nil {
		t.Fatalf("匿名或混排不符：%+v", second)
	}
	third, e := read("校园联调", *second.NextCursor, 1)
	must(e)
	if len(third.Items) != 1 || third.Items[0].Kind != "story" || third.Items[0].ID != story || third.NextCursor != nil {
		t.Fatalf("故事页不符：%+v", third)
	}
	_, e = read("其他", *first.NextCursor, 1)
	if !errors.Is(e, command.ErrInvalid) {
		t.Fatal("跨标签游标未拒绝", e)
	}
	token := uuid.NewString()
	hash := sha256.Sum256([]byte(token))
	exec("INSERT INTO public.sessions(id,account_id,token_hash,auth_epoch,expires_at) VALUES(?,?::uuid,?,1,clock_timestamp()+interval '1 hour')", uuid.NewString(), "dc020043-0000-4000-8000-000000000001", hash[:])
	_, e = w.Hashtags(ctx, token, "", "校园联调", *first.NextCursor, 1, p.ReadHashtagPost)
	if !errors.Is(e, command.ErrInvalid) {
		t.Fatal("跨会话游标未拒绝", e)
	}
	var n int
	must(db.Raw("SELECT (SELECT count(*) FROM public.story_views)+(SELECT count(*) FROM public.wish_detail_views)+(SELECT count(*) FROM public.content_view_events)").Scan(&n).Error)
	if n != 0 {
		t.Fatal("列表读取误增浏览", n)
	}
	// SQL 分词不能随隔离库的 C locale 改变；包含非 BMP 字母、下划线、各类数字以及长度边界。
	accepted := strings.Repeat("字", 20)
	var names []string
	must(db.Raw("SELECT * FROM public.content_hashtag_words(?)", "#ＡＢＣ ＃abc #𠀀_① #⑩_Ⅻ #考研资料 考研 #"+accepted+" #"+accepted+"字").Scan(&names).Error)
	slices.Sort(names)
	want := []string{"abc", "𠀀_1", "10_xii", "考研资料", accepted}

	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("规范化：%v", names)
	}
	for _, invalid := range []string{"", "##考研", "#＃考研", "＃#考研", "考 研", strings.Repeat("字", 21)} {
		if _, e = read(invalid, "", 1); !errors.Is(e, command.ErrInvalid) {
			t.Fatal("无效标签", invalid, e)
		}
	}
	// 单次规范化后可能出现斜线或多于 20 个码点，继承旧标题不可把规范键重复送入分词器。
	expanded := strings.Repeat("⑩", 20)
	exec("UPDATE public.wish_versions SET public_title=? WHERE wish_id=?", "#½ #"+expanded, story)
	for _, raw := range []string{"#½", "#" + expanded, "#1"} {
		result, e := read(raw, "", 10)
		must(e)
		if (raw != "#1" && (len(result.Items) != 1 || result.Items[0].Kind != "story")) || (raw == "#1" && len(result.Items) != 0) {
			t.Fatalf("继承词 %q 的精确匹配有误：%+v", raw, result)
		}
	}
	exec("UPDATE public.wish_versions SET public_title='#新话题 共读' WHERE wish_id=?", story)
	renamed, e := read("新话题", "", 10)
	must(e)
	if len(renamed.Items) != 1 || renamed.Items[0].Kind != "story" {
		t.Fatal("故事未继承当前心愿标题", renamed)
	}
	// 即使历史关系意外残留，不能用旧父标题定位新版故事。
	exec("UPDATE public.content_hashtags SET title_version=0 WHERE kind='story' AND tag_key='新话题' AND target_id=?", story)
	stale, e := read("新话题", "", 10)
	must(e)
	if len(stale.Items) != 0 {
		t.Fatal("过期的故事标题索引仍可读取", stale)
	}
	exec("UPDATE public.wish_versions SET public_topics='[]', public_title_topics='[]' WHERE wish_id=?", story)
	visible, e := w.Story(ctx, "", "", story)
	must(e)
	if visible.Topics != nil || visible.InheritedTopics == nil || len(visible.InheritedTopics) > 0 {
		t.Fatal("旧故事正文的新版投影未区分缺失话题与明确空的父标题话题")
	}
	legacy, e := w.Story(contentquery.WithTopicsCapability(ctx, false), "", "", story)
	must(e)
	if legacy.InheritedTopics != nil {
		t.Fatal("老客户端收到了新版继承字段")
	}
	exec("INSERT INTO public.privacy_holds(id,target_kind,target_id,hold_epoch,required_content_version) VALUES(?,'wish',?,1,1)", uuid.NewString(), target)
	exec("UPDATE public.whisper_posts SET lifecycle='withdrawn',publish_intent=false,published_content_version=NULL WHERE id=?", target)
	remaining, e := read("校园联调", "", 1)
	must(e)
	if len(remaining.Items) != 1 || remaining.Items[0].Kind != "story" || remaining.NextCursor != nil {
		t.Fatal("屏障/撤回后未补页", remaining)
	}
	// 模拟结构升级登记待回填；两次执行都复核当前版本，已撤回源不能复活。
	exec("DELETE FROM public.content_hashtags")
	exec("INSERT INTO public.content_hashtag_backfill(family,target_id) VALUES('wish',?),('wish',?),('whisper',?)", target, story, target)
	_, e = read("校园联调", "", 5)
	if !errors.Is(e, command.ErrUnavailable) {
		t.Fatal("回填期间错误开放", e)
	}
	must(migration.BackfillHashtags(ctx, db, log))
	must(migration.BackfillHashtags(ctx, db, log))
	remaining, e = read("校园联调", "", 5)
	must(e)
	if len(remaining.Items) != 1 || remaining.Items[0].Kind != "story" {
		t.Fatal("回填后范围错误", remaining)
	}

	// 已取到回填候选时并发撤回。用 PostgreSQL 实际阻塞关系确认两个事务的交错顺序。
	exec("INSERT INTO public.content_hashtag_backfill(family,target_id) VALUES('wish',?)", story)
	withdraw := db.Begin()
	must(withdraw.Error)
	defer withdraw.Rollback()
	var pid int
	must(withdraw.Raw("SELECT pg_backend_pid() FROM public.wishes WHERE id=? FOR UPDATE", story).Scan(&pid).Error)
	done := make(chan error, 1)
	go func() { done <- migration.BackfillHashtags(ctx, db, log) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		must(db.Raw("SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE ?=ANY(pg_blocking_pids(pid)))", pid).Scan(&waiting).Error)
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("回填未等待来源行锁")
		}
		time.Sleep(10 * time.Millisecond)
	}
	must(withdraw.Exec("UPDATE public.story_versions SET withdrawn_at=clock_timestamp(),moderation_status='obsolete',public_body=NULL WHERE wish_id=?", story).Error)
	must(withdraw.Commit().Error)
	must(<-done)
	remaining, e = read("校园联调", "", 5)
	must(e)
	if len(remaining.Items) != 0 || remaining.NextCursor != nil {
		t.Fatal("交错回填恢复了撤回内容", remaining)
	}
}
