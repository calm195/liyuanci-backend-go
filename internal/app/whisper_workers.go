package app

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/execution/durable"
	"github.com/calm195/liyuanci-backend-go/internal/execution/workrunner"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/privacy"
	"github.com/calm195/liyuanci-backend-go/internal/modules/studentauth"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/platform"
)

func runContentSettings(ctx context.Context, cfg RuntimeSettings, environment string, log *zap.Logger, check bool) (err error) {
	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	r, e := openRuntimeResources(startup, cfg, log)
	if e != nil {
		return e
	}
	defer func() {
		if r.close() != nil {
			err = command.ErrUnavailable
		}
	}()
	db, e := r.pool(startup)
	if e != nil {
		return e
	}
	if e = r.check(startup, db); e != nil {
		return e
	}
	if e = r.rules(startup, db); e != nil {
		return e
	}
	for _, scope := range []string{"account", "evidence"} {
		if e = observeRecovery(startup, db, r.journal, scope, log); e != nil {
			return e
		}
	}
	resources, e := runtimeCareResources(startup, db, cfg)
	if e != nil {
		return e
	}
	if resources.Version == "" || !cfg.LocalTest && resources.Care == nil {
		return command.ErrUnavailable
	}
	scanner, e := moderation.NewWhisperWorker(
		db,
		log,
		r.codec,
		r.gateway,
		r.gateway,
		moderation.WorkerConfig{
			Consumer:        durable.ConsumerConfig(cfg.Tasks.Consumer),
			AnalysisTimeout: cfg.Tasks.AnalysisTimeout,
			Care:            resources.Care,
		},
	)
	if e != nil {
		return e
	}
	unlock, e := whisper.NewCapsuleUnlockWorker(db, log, durable.ConsumerConfig(cfg.Tasks.Consumer))
	if e != nil {
		return e
	}
	if check {
		return nil
	}
	runners := []*workrunner.Worker{}
	defer func() {
		for i := len(runners) - 1; i >= 0; i-- {
			if runners[i].Close() != nil {
				err = command.ErrUnavailable
			}
		}
	}()
	for i, scanner := range []workrunner.Scanner{scanner, unlock} {
		runner, e := workrunner.OpenDatabase(startup, scanner, log.With(zap.String("scanner", []string{"whispers", "capsule"}[i])), cfg.Tasks.ScanInterval, cfg.Tasks.OperationTimeout)
		if e != nil {
			return e
		}
		runners = append(runners, runner)
	}
	log.Info("树洞内容进程启动完成", zap.String("result", "success"), zap.String("resource_version", resources.Version))
	defer platform.StartHeartbeat(ctx, log, "business-whispers")()
	defer startTelemetry(ctx, db, log, "whispers", cfg.JournalFile, false)()
	<-ctx.Done()
	return nil
}

func runPrivacySettings(ctx context.Context, cfg RuntimeSettings, scope string, recoverOnly bool, log *zap.Logger, check bool) (err error) {
	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	r, e := openRuntimeResources(startup, cfg, log)
	if e != nil {
		return e
	}
	defer func() {
		if r.close() != nil {
			err = command.ErrUnavailable
		}
	}()
	db, e := r.pool(startup)
	if e != nil {
		return e
	}
	if scope == "account" {
		if e := learningSchema(startup, db); e != nil {
			return e
		}
	}
	pcfg := r.privacyConfig()
	if scope == "account" && cfg.Tencent.Enabled {
		objects, failure := openObjectGateway(cfg, max(studentauth.AvatarMaxBytes, 20<<20), log)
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
	if scope == "evidence" {
		pcfg.Key = cfg.EvidenceKey
	}
	service, e := privacy.New(db, r.journal, r.codec, log, pcfg)
	if e != nil {
		return e
	}
	if check {
		return nil
	}
	if e = scanDeletionJournal(ctx, db, r.journal, scope, cfg.Tasks.OperationTimeout, nil); e != nil {
		return e
	}
	log.Info(
		"树洞隐私进程启动完成",
		zap.String("scope", scope),
		zap.Bool("recovery_only", recoverOnly),
		zap.String("result", "success"),
	)
	if !recoverOnly {
		defer platform.StartHeartbeat(ctx, log, "business-"+scope)()
		defer startTelemetry(ctx, db, log, scope, cfg.JournalFile, false)()
		return service.Run(ctx, scope, cfg.Tasks.ScanInterval)
	}
	return recoverDeletion(ctx, service, db, r.journal, scope, cfg.Tasks.OperationTimeout)
}
