package app

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/studentauth"
	"github.com/calm195/liyuanci-backend-go/internal/modules/studentcard"
	"github.com/calm195/liyuanci-backend-go/internal/platform"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// developmentWorkerSessions 禁止工作进程误用上传入口；持久工作按数据库账号状态重新授权。
type developmentWorkerSessions struct{}

// Current 禁止本地worker作为学生会话来源，开发模拟不绕过授权。
func (developmentWorkerSessions) Current(context.Context, string, string) (studentauth.Me, error) {
	return studentauth.Me{}, command.ErrUnavailable
}

// CheckCardWorker 验证工作身份、业务结构和共享目录，不消费或修改持久任务。
func CheckCardWorker(ctx context.Context, cfg DevelopmentSettings, logger *zap.Logger) (err error) {
	defer finishDevelopment(logger, "card_worker_check", time.Now(), &err)
	_, closePool, err := cfg.pool(ctx, logger)
	if err != nil {
		return err
	}
	defer func() {
		if closePool() != nil {
			err = command.ErrUnavailable
		}
	}()
	_, _, closeMedia, e := developmentMedia("integration", cfg, logger)
	if e != nil {
		return e
	}
	closeMedia()
	return nil
}

// runCardWorker 只在开发或隔离集成环境装配学生卡扫描，检查模式不消费任务。
// 取消后等待在途处理返回，再由宿主释放数据库和对象客户端。
func runCardWorker(ctx context.Context, environment string, cfg DevelopmentSettings, logger *zap.Logger, check bool) (err error) {
	if logger == nil {
		return command.ErrInvalid
	}
	defer finishDevelopment(logger, "card_worker", time.Now(), &err)
	if (environment != "integration" && environment != "development") || cfg.DatabaseDSN == "" {
		return command.ErrInvalid
	}
	startup, cancel := context.WithTimeout(ctx, 15*time.Second)
	db, closePool, err := cfg.pool(startup, logger)
	cancel()
	if err != nil {
		return err
	}
	defer func() {
		started := time.Now()
		failure := closePool()
		finishDevelopment(logger, "card_worker_pool_close", started, &failure)
		if failure != nil {
			err = command.ErrUnavailable
		}
	}()
	objects, scanner, closeMedia, e := developmentMedia(environment, cfg, logger)
	if e != nil {
		return e
	}
	defer closeMedia()
	codec, err := securedata.New(&local.IdentityKeys{WrapKey: cfg.WrapKey, LookupKey: cfg.LookupKey, Logger: logger}, logger)
	if err != nil {
		return err
	}
	service, err := studentcard.New(db, logger, developmentWorkerSessions{}, codec, objects, scanner, studentcard.Config{
		DecodeSlots: 1,
		MaxBytes:    developmentCardMaxBytes,
		MaxPixels:   4_000_000,
		ReceiptKey:  cfg.CardKey,
		Command:     developmentCommandConfig(),
		Lease:       developmentCardLease,
		RetryDelay:  time.Minute,
		MaxAttempts: 3,
	})
	if err != nil {
		return err
	}
	if check {
		return nil
	}
	defer platform.StartHeartbeat(ctx, logger, "business-card")()
	defer startTelemetry(ctx, db, logger, "card", cfg.JournalFile, false)()
	logger.Info("开发学生卡工作进程启动完成", zap.Bool("simulated", environment == "integration" && !cfg.Tencent.Enabled), zap.String("result", "success"))
	// 每轮结束后等待，空队列和失败都不能形成热循环；工作失败由服务边界持久化和记录。
	for ctx.Err() == nil {
		_, _ = service.ProcessNext(ctx, "")
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	return nil
}
