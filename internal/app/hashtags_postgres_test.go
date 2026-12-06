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
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/migration"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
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

// TestPostgresPublicationMaterials 核对管理详情和公众号导出均复用同版公开署名及话题。
func TestPostgresPublicationMaterials(t *testing.T) {
	ctx := context.Background()
	db, wishes, whispers, review := publicContentFixture(t)
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	exec := func(query string, args ...any) { t.Helper(); must(db.Exec(query, args...).Error) }
	admin, token := uuid.NewString(), uuid.NewString()
	hash := sha256.Sum256([]byte(token))
	exec("INSERT INTO public.admin_accounts(id,credential_ref) VALUES(?,?)", admin, "synthetic-publication-reviewer")
	exec("INSERT INTO public.admin_role_bindings(admin_id,role) VALUES(?,'super_admin')", admin)
	exec("INSERT INTO public.sessions(id,admin_id,token_hash,auth_epoch,expires_at) VALUES(?,?,?,1,now()+interval '1 hour')", uuid.NewString(), admin, hash[:])
	const story = "dc020043-0000-4000-8000-000000000012"
	const post = "dc020043-0000-4000-8000-000000000011"
	w, err := moderation.NewAdminWishContent(review, wishes)
	must(err)
	p, err := moderation.NewAdminWhisperContent(review, whispers)
	must(err)
	exec("UPDATE public.wishes SET identity_mode='semi' WHERE id=?", story)
	exec(`UPDATE public.wish_versions SET public_body='约定一起读书',public_topics='["#读书","#如约"]',public_title_topics='["#如约"]' WHERE wish_id=?`, story)
	exec(`UPDATE public.story_versions SET public_body='顺利结束',public_topics='["＃如约","#同伴"]',public_title_topics='[]' WHERE wish_id=?`, story)
	t.Run("半匿名心愿与还愿使用公开别名", func(t *testing.T) {
		publicStory, err := wishes.Story(ctx, "", "", story)
		must(err)
		preview, err := w.DetailWithStats(ctx, token, "wish-preview", story, 0, false)
		must(err)
		alias := publicStory.Author.Nickname
		if !strings.HasPrefix(alias, "心愿友") || preview.Original == nil || preview.Story == nil ||
			preview.Original.Author != alias || preview.Story.Author != alias || preview.Requester == alias {
			t.Error("后台公开材料与故事公开署名不一致")
		}
		draft, err := w.Export(ctx, token, "wish-export", story)
		must(err)
		if strings.Count(draft, alias) != 2 || strings.Contains(draft, "校园联调同学") {
			t.Error("公众号草稿的两处公开署名不正确")
		}
	})
	t.Run("心愿与还愿已审话题分别导出", func(t *testing.T) {
		preview, err := w.DetailWithStats(ctx, token, "topic-preview", story, 0, false)
		must(err)
		if preview.Original == nil || preview.Story == nil || !slices.Equal(preview.Original.Topics, []string{"#读书", "#如约"}) ||
			!slices.Equal(preview.Story.Topics, []string{"#如约", "#同伴"}) {
			t.Fatal("预览话题顺序或继承去重错误")
		}
		draft, err := w.Export(ctx, token, "topic-export", story)
		must(err)
		original, after, ok := strings.Cut(draft, "## 还愿故事")
		if !ok || !strings.Contains(original, `\#读书 \#如约`) || !strings.Contains(after, `\#如约 \#同伴`) ||
			strings.Count(after, "如约") != 1 || strings.Contains(original, "#同伴") {
			t.Error("导出的心愿与还愿话题不完整")
		}
	})
	t.Run("悄悄话兼容历史正文和独立话题", func(t *testing.T) {
		legacy, err := p.Export(ctx, token, "legacy-export", post)
		must(err)
		if strings.Count(legacy, `\#校园联调`) != 1 {
			t.Fatal("历史正文话题应按原文仅出现一次")
		}
		exec(`UPDATE public.whisper_post_versions SET public_body='完整正文 #读书_计划',public_topics='["#读书_计划","＃同学"]',public_title_topics='[]' WHERE post_id=?`, post)
		preview, err := p.DetailWithStats(ctx, token, "post-preview", post, 0, false)
		must(err)
		if preview.Original == nil || !slices.Equal(preview.Original.Topics, []string{"#读书_计划", "＃同学"}) {
			t.Fatal("悄悄话预览丢失原始话题")
		}
		draft, err := p.Export(ctx, token, "post-export", post)
		must(err)
		if !strings.Contains(draft, `\#读书\_计划 ＃同学`) || !strings.Contains(draft, "> 完整正文\n") ||
			strings.Count(draft, `\#读书\_计划`) != 1 {
			t.Error("悄悄话独立话题或正文未按 Markdown 转义导出")
		}
		exec(`UPDATE public.whisper_post_versions SET public_topics='[]' WHERE post_id=?`, post)
		empty, err := p.Export(ctx, token, "empty-topics-export", post)
		must(err)
		if !strings.Contains(empty, "> 完整正文 "+`\#读书\_计划`) || strings.Contains(empty, "＃同学") {
			t.Error("明确空话题应保留审核正文，并移除旧版独立话题")
		}
	})
}

func publicContentFixture(t *testing.T) (*gorm.DB, *wish.Service, *whisper.Service, *moderation.Service) {
	t.Helper()
	dsn := testconfig.Value("wish_lifecycle_test_dsn")
	if dsn == "" {
		t.Skip("需原生隔离 PostgreSQL")
	}
	log := zap.NewNop()
	db, _, _ := applicationDatabase(t, dsn)
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	fixture, e := os.ReadFile("testdata/hashtags.sql")
	must(e)
	must(db.Exec(string(fixture)).Error)
	codec, e := securedata.New(unavailable{}, log)
	must(e)
	cmd := command.Config{Timeout: 8 * time.Second, LockTimeout: time.Second, ReceiptTTL: time.Hour, MaxAttempts: 2}
	key := bytes.Repeat([]byte{44}, 32)
	w, e := wish.NewService(db, log, codec, nil, wish.ServiceConfig{Command: cmd, ReceiptKey: key, MaxStoryBytes: 65536})
	must(e)
	p, e := whisper.NewService(db, log, codec, hashtagReadDeps{}, hashtagReadDeps{}, nil, whisper.Config{Command: cmd, Enabled: true, CursorKey: key, ReceiptKey: key})
	must(e)
	review, e := moderation.New(db, log, codec, moderation.Config{Command: cmd, CursorKey: key, MaxEntries: 100})
	must(e)
	return db, w, p, review
}

// TestPostgresHashtags 使用单应用账号及三个真实领域投影；公开样例均来自隔离数据库。
func TestPostgresHashtags(t *testing.T) {
	ctx, log := context.Background(), zap.NewNop()
	db, w, p, _ := publicContentFixture(t)
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	exec := func(query string, args ...any) { t.Helper(); must(db.Exec(query, args...).Error) }
	read := func(raw, cursor string, limit int) (wish.HashtagPage, error) {
		return w.Hashtags(ctx, "", "", raw, cursor, limit, p.ReadHashtagPost)
	}
	const target = "dc020043-0000-4000-8000-000000000011"
	const story = "dc020043-0000-4000-8000-000000000012"
	t.Run("自然到期记录在候选查询过滤", func(t *testing.T) {
		seed := db.Begin()
		must(seed.Error)
		defer seed.Rollback()
		must(seed.Exec(`INSERT INTO public.wishes(id,owner_id,state,current_content_version,category,campus,expires_at,published_at)
			SELECT gen_random_uuid(),owner_id,'published',1,category,campus,now()-interval '1 day',now()-interval '8 days'
			FROM public.wishes CROSS JOIN generate_series(1,130) WHERE id=?`, target).Error)
		must(seed.Exec(`INSERT INTO public.content_registry(id,kind,entity_id,content_version,author_id,status,school_related,school_detection_version,school_detection_state)
			SELECT gen_random_uuid(),'wish',id,1,owner_id,'approved',false,'synthetic','completed'
			FROM public.wishes WHERE expires_at<now() AND state='published'`).Error)
		must(seed.Exec(`INSERT INTO public.moderation_tasks(id,content_id,content_version,subject_epoch,restriction_epoch,status,decision)
			SELECT gen_random_uuid(),r.id,1,1,1,'approved','approved' FROM public.content_registry r
			JOIN public.wishes w ON w.id=r.entity_id WHERE r.kind='wish' AND w.expires_at<now() AND w.state='published'`).Error)
		must(seed.Exec(`INSERT INTO public.wish_versions(wish_id,content_version,body_cipher,public_body,moderation_status,school_related,school_detection_version,school_detection_state,review_task_id)
			SELECT w.id,1,'{}','#已到期 #校园联调','approved',false,'synthetic','completed',t.id FROM public.wishes w
			JOIN public.content_registry r ON r.kind='wish' AND r.entity_id=w.id
			JOIN public.moderation_tasks t ON t.content_id=r.id WHERE w.expires_at<now() AND w.state='published'`).Error)
		must(seed.Commit().Error)
		exec("UPDATE public.wishes SET expires_at=now()-interval '1 day' WHERE id=?", story)
		var indexed int
		must(db.Raw("SELECT count(*) FROM public.content_hashtags WHERE tag_key='已到期'").Scan(&indexed).Error)
		if indexed != 130 {
			t.Fatal("过期候选数量不符", indexed)
		}
		var candidates int64
		var batches, wishReads int
		const callback = "test:count_hashtag_candidates"
		must(db.Callback().Query().After("gorm:query").Register(callback, func(query *gorm.DB) {
			if query.Statement.Schema == nil {
				return
			}
			switch query.Statement.Schema.Table {
			case "public.content_hashtags":
				batches++
				candidates += query.RowsAffected
			case "public.wishes":
				wishReads++
			}
		}))
		defer db.Callback().Query().Remove(callback)
		empty, e := read("已到期", "", 1)
		must(e)
		t.Logf("纯过期话题：%d 次候选查询、%d 个候选、%d 次心愿读取", batches, candidates, wishReads)
		if batches != 1 || candidates != 0 || wishReads != 0 || len(empty.Items) != 0 || empty.NextCursor != nil {
			t.Error("纯过期话题应一次返回空页并跳过心愿读取")
		}
		batches, candidates, wishReads = 0, 0, 0
		mixed, e := read("校园联调", "", 5)
		must(e)
		t.Logf("混合话题：%d 次候选查询、%d 个候选、%d 次心愿读取", batches, candidates, wishReads)
		if batches != 1 || candidates != 3 || wishReads != 2 || len(mixed.Items) != 3 || mixed.NextCursor != nil {
			t.Errorf("混合话题返回 %d 个候选、%d 条记录，期望各 3 个", candidates, len(mixed.Items))
		}
	})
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
