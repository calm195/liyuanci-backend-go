package app

import (
	"context"
	"os"
	"testing"

	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

// 检查独立标签完全替代旧文本提取、父标题继承和故事撤回。每次运行使用隔离数据库。
func TestPostgresStructuredTopicIndex(t *testing.T) {
	dsn := testconfig.Value("wish_lifecycle_test_dsn")
	if dsn == "" {
		t.Skip("需原生隔离 PostgreSQL")
	}
	db, _, _ := applicationDatabase(t, dsn)
	db = db.WithContext(context.Background())
	exec := func(sql string, args ...any) {
		t.Helper()
		if err := db.Exec(sql, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile("testdata/hashtags.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(data))
	const wish = "dc020043-0000-4000-8000-000000000011"
	const story = "dc020043-0000-4000-8000-000000000012"
	count := func(kind, id, key string, want int) {
		t.Helper()
		var n int
		if err := db.Raw("SELECT count(*) FROM public.content_hashtags WHERE kind=? AND target_id=? AND tag_key=?", kind, id, key).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Fatalf("%s %s 有 %d 条，应为 %d", kind, key, n, want)
		}
	}
	exec(`UPDATE public.wish_versions SET public_topics='["＃ＡＩ","#正文专属"]', public_title_topics='["＃ＡＩ"]' WHERE wish_id=?`, story)
	exec(`UPDATE public.story_versions SET public_topics='["#读书"]',public_title_topics='[]' WHERE wish_id=?`, story)
	count("story", story, "ai", 1)
	count("story", story, "正文专属", 0)
	count("story", story, "读书", 1)
	count("story", story, "校园联调", 0)
	exec(`UPDATE public.whisper_post_versions SET public_topics='[]',public_title_topics='[]' WHERE post_id=?`, wish)
	count("whisper", wish, "校园联调", 0)
	count("wish", wish, "校园联调", 1)
	exec(`UPDATE public.story_versions SET withdrawn_at=clock_timestamp(),moderation_status='obsolete',public_body=NULL WHERE wish_id=?`, story)
	count("story", story, "读书", 0)
	count("story", story, "ai", 0)
}
