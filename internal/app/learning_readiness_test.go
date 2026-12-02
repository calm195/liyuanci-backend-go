package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/migration"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

// TestPostgresLearningSchemaReadiness 核对旧结构拒绝启动，升级后开发 API 及账号清理可用。
func TestPostgresLearningSchemaReadiness(t *testing.T) {
	dsn, redisAddress := testconfig.Value("whisper_text_test_dsn"), testconfig.Value("whisper_redis_test_address")
	if dsn == "" || redisAddress == "" {
		t.Skip("需显式隔离 PostgreSQL 和 Redis")
	}
	ctx, log := context.Background(), zap.NewNop()
	db, shared, _ := applicationDatabase(t, dsn)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// 在本测试独占的空库中按逆序回退到课程评论交付前，保持连续账本。
	downs, err := filepath.Glob("../migration/sql/*.down.sql")
	must(err)
	must(db.Transaction(func(tx *gorm.DB) error {
		for i := len(downs) - 1; i >= 0 && filepath.Base(downs[i]) >= "0041_"; i-- {
			down, err := os.ReadFile(downs[i])
			if err != nil {
				return err
			}
			if err := tx.Exec(string(down)).Error; err != nil {
				return err
			}
		}
		return tx.Exec(`DELETE FROM public.schema_migrations WHERE version>=41`).Error
	}))
	cfg, path := developmentCommandDocument(t)
	cfg.Database = databaseSettings(shared)
	for _, directory := range []string{cfg.Business.Runtime.ObjectDirectory, filepath.Dir(cfg.Business.Runtime.JournalFile)} {
		must(os.MkdirAll(directory, 0700))
	}
	must(os.WriteFile(path, mustYAML(t, cfg), 0600))
	settings, err := loadDevelopmentFixture(t, path)
	must(err)
	client := redis.NewClient(&redis.Options{Addr: redisAddress})
	t.Cleanup(func() { _ = client.Close() })
	additionalReady := func(context.Context) error { return nil }
	if _, _, err := OpenDevelopment(ctx, "integration", settings, client, log, additionalReady); !errors.Is(err, command.ErrUnavailable) {
		t.Fatalf("旧结构应阻止 API 启动：%v", err)
	}
	if err := RunPrivacyWorker(ctx, "integration", settings, "account", log, true, false); !errors.Is(err, command.ErrUnavailable) {
		t.Fatalf("旧结构应阻止账号清理进程启动：%v", err)
	}
	must(migration.RunApplication(ctx, db, log, "up"))
	must(InitializeDevelopment(ctx, settings, log, cfg.Bootstrap.Login))
	must(RunPrivacyWorker(ctx, "integration", settings, "account", log, true, false))
	router, closeAPI, err := OpenDevelopment(ctx, "integration", settings, client, log, additionalReady)
	must(err)
	t.Cleanup(func() { must(closeAPI()) })
	ready := func(want int) {
		t.Helper()
		reply := httptest.NewRecorder()
		router.ServeHTTP(reply, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if reply.Code != want {
			t.Fatalf("就绪探测 got=%d want=%d", reply.Code, want)
		}
	}
	ready(http.StatusOK)
	must(db.Exec(`ALTER FUNCTION public.learning_style_summary(uuid) RENAME TO learning_style_summary_missing`).Error)
	ready(http.StatusServiceUnavailable)
}
