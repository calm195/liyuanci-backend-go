package app

import (
	"context"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/privacy"
	"github.com/calm195/liyuanci-backend-go/internal/modules/studentauth"
	"github.com/calm195/liyuanci-backend-go/internal/platform"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

func developmentPrivacyConfig(cfg DevelopmentSettings) privacy.Config {
	return privacy.Config{
		Command:    developmentCommandConfig(),
		Key:        privacy.DeriveKey(cfg.WishKey),
		ReceiptTTL: 7 * 24 * time.Hour,
		RetryDelay: time.Minute,
	}
}

func openDevelopmentJournal(ctx context.Context, cfg DevelopmentSettings, logger *zap.Logger) (out recoveryJournal, closeAll func(), err error) {
	codec, e := securedata.New(local.Keys{Key: cfg.RecoveryWrapKey, Logger: logger}, logger)
	if e != nil {
		return nil, nil, e
	}
	journal, e := privacy.NewFileJournal(cfg.JournalFile, codec, logger, cfg.Tasks.JournalSnapshot)
	return journal, func() {}, e
}

// RunPrivacyWorker 用于开发数据库清理；使用本机脱敏策略及与开发 API 一致的私有对象适配器。
func RunPrivacyWorker(ctx context.Context, environment string, cfg DevelopmentSettings, scope string, logger *zap.Logger, check, recoverOnly bool) (err error) {
	if logger == nil {
		return command.ErrInvalid
	}
	defer finishDevelopment(logger, "privacy_worker", time.Now(), &err)
	if (environment != "integration" && environment != "development") || (scope != "account" && scope != "evidence") {
		return command.ErrInvalid
	}
	startup, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	journal, closeJournal, e := openDevelopmentJournal(startup, cfg, logger)
	if e != nil {
		return e
	}
	defer closeJournal()
	var db *gorm.DB
	var closePool func() error
	db, closePool, e = cfg.pool(startup, logger)
	if e != nil {
		return e
	}
	defer func() {

		e := closePool()
		finishDevelopment(logger, "privacy_worker_pool_close", time.Now(), &e)
	}()
	if scope == "account" {
		if e := learningSchema(startup, db); e != nil {
			return e
		}
	}
	codec, e := securedata.New(&local.IdentityKeys{WrapKey: cfg.WrapKey, LookupKey: cfg.LookupKey, Logger: logger}, logger)
	if e != nil {
		return e
	}
	policy := local.WhisperProvider{Logger: logger}
	pcfg := developmentPrivacyConfig(cfg)
	if scope == "account" && !cfg.Tencent.Enabled && environment == "integration" {
		pcfg.AccountObjects = &local.Objects{Root: cfg.ObjectDirectory, Logger: logger}
	}
	if scope == "account" && cfg.Tencent.Enabled {
		objects, failure := openObjectGateway(RuntimeSettings{Tencent: cfg.Tencent, ProviderTimeout: cfg.ProviderTimeout}, max(studentauth.AvatarMaxBytes, 20<<20), logger)
		if failure != nil {
			return failure
		}
		defer objects.Close()
		pcfg.AccountObjects, _ = objects.(privacy.AccountObjects)
		pcfg.AvatarObjects = objects
		if images, ok := objects.(privacy.WhisperImageObjects); ok {
			pcfg.WhisperImageObjects = images
		}
		if images, ok := objects.(privacy.WishImageObjects); ok {
			pcfg.WishImageObjects = images
		}
		if resourceObjects, ok := objects.(privacy.ResourceObjects); ok {
			pcfg.ResourceObjects = resourceObjects
		}
	}
	pcfg.Redactor = policy
	s, e := privacy.New(db, journal, codec, logger, pcfg)
	if e != nil {
		return e
	}
	if check {
		return nil
	}
	if e = scanDeletionJournal(ctx, db, journal, scope, 30*time.Second, nil); e != nil {
		return e
	}
	// 恢复模式先重放账本，再排空当前域；未完成任务不得报告恢复成功。
	if recoverOnly {
		return recoverDeletion(ctx, s, db, journal, scope, 30*time.Second)
	}
	logger.Info(
		"开发隐私工作进程启动完成",
		zap.String("scope", scope),
		zap.Bool("external_cleanup_configured", pcfg.AccountObjects != nil),
		zap.String("result", "success"),
	)
	defer platform.StartHeartbeat(ctx, logger, "business-"+scope)()
	defer startTelemetry(ctx, db, logger, scope, cfg.JournalFile, false)()
	return s.Run(ctx, scope, time.Second)
}
