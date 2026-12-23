package app

import (
	"context"
	"errors"
	"fmt"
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
	// 使用测试库中已应用的版本 SQL 回退，结构与账本始终处于同一版本。
	rollbackFrom := func(version int) {
		t.Helper()
		downs, err := filepath.Glob("../migration/sql/*.down.sql")
		must(err)
		first := fmt.Sprintf("%04d_", version)
		must(db.Transaction(func(tx *gorm.DB) error {
			for i := len(downs) - 1; i >= 0 && filepath.Base(downs[i]) >= first; i-- {
				down, err := os.ReadFile(downs[i])
				if err != nil {
					return err
				}
				if err := tx.Exec(string(down)).Error; err != nil {
					return err
				}
			}
			return tx.Exec("DELETE FROM public.schema_migrations WHERE version>=?", version).Error
		}))
	}
	rollbackFrom(41)
	cfg, path := developmentCommandDocument(t)
	cfg.Database = databaseSettings(shared)
	cfg.Redis.Address = redisAddress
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
	rollbackFrom(78)
	ready(http.StatusServiceUnavailable)
	if err := RunContentWorker(ctx, "integration", settings, ContentWorkerConfig{Check: true}, log); !errors.Is(err, command.ErrUnavailable) {
		t.Fatal("缺少任务盒重试列时内容进程应拒绝启动", err)
	}
	must(migration.RunApplication(ctx, db, log, "up"))
	ready(http.StatusOK)
	rollbackFrom(77)
	ready(http.StatusServiceUnavailable)
	if _, _, err := OpenDevelopment(ctx, "integration", settings, client, log, additionalReady); !errors.Is(err, command.ErrUnavailable) {
		t.Fatalf("缺少分享配置表时应拒绝启动开发 API：%v", err)
	}
	must(migration.RunApplication(ctx, db, log, "up"))
	ready(http.StatusOK)
	rollbackFrom(47)
	ready(http.StatusServiceUnavailable)
	must(migration.RunApplication(ctx, db, log, "up"))
	rollbackFrom(46)
	ready(http.StatusServiceUnavailable)
	if _, _, err := OpenDevelopment(ctx, "integration", settings, client, log, additionalReady); !errors.Is(err, command.ErrUnavailable) {
		t.Fatalf("缺少公开素材函数时应拒绝启动开发 API：%v", err)
	}
	if err := RunServer(ctx, ServerOptions{ConfigFile: path, Check: true}); err == nil {
		t.Fatal("开发 API 依赖诊断接受了旧结构")
	}
	if err := RunPrivacyWorker(ctx, "integration", settings, "account", log, true, false); !errors.Is(err, command.ErrUnavailable) {
		t.Fatalf("缺少线上对象明细与课程短评表时应拒绝清理进程启动：%v", err)
	}
	must(migration.RunApplication(ctx, db, log, "up"))
	must(RunPrivacyWorker(ctx, "integration", settings, "account", log, true, false))
	must(RunServer(ctx, ServerOptions{ConfigFile: path, Check: true}))
	ready(http.StatusOK)
	must(db.Exec(`ALTER FUNCTION public.learning_style_summary(uuid) RENAME TO learning_style_summary_missing`).Error)
	ready(http.StatusServiceUnavailable)
}
