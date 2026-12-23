package app

import (
	"context"
	"sync"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/migration"
	"github.com/calm195/liyuanci-backend-go/internal/modules/blockpolicy"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/privacy"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/platform"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// provider 是宿主消费的供应商能力；实现不依赖app，宿主拥有其关闭责任。
type provider interface {
	Ready(context.Context) error
	Close()
	AnalyzeWhisper(context.Context, string, string, whisper.IdentityInput) (moderation.WhisperAssessment, error)
	ClassifyWhisperCapsule(context.Context, string) (moderation.MessageAssessment, error)
	Redact(context.Context, string, string) (string, error)
}

type recoveryJournal interface {
	privacy.Journal
	AccountRecoveryRound(context.Context, bool) (string, error)
	FinishAccountRecovery(context.Context, string) error
	AllIntents(context.Context, string, int) ([]privacy.Intent, error)
}

// runtimeResources 拥有本次装配的业务池、网关和加密账本；不拥有调用方传入的Redis。
// API与各类worker分别创建资源，不在进程间共享可变客户端。
type runtimeResources struct {
	closeOnce sync.Once
	closeErr  error
	cfg       RuntimeSettings
	log       *zap.Logger
	gateway   provider
	codec     *securedata.Codec
	journal   recoveryJournal
	closes    []func() error
	database  *gorm.DB
}

func finish(log *zap.Logger, op string, start time.Time, err *error) {
	result := "success"
	if *err != nil {
		result = "failure"
	}
	log.Info(
		"应用运行操作完成",
		zap.String("operation", op),
		zap.String("result", result),
		zap.Duration("duration", time.Since(start)),
	)
}

// close 必须在HTTP请求或扫描协程结束后调用，逆序释放全部资源，即使其中一项失败。
// 失败清理与宿主停止可重复调用；释放只执行一次，并保留首次关闭结果。
func (r *runtimeResources) close() (err error) {
	defer finish(r.log, "resources_close", time.Now(), &err)
	r.closeOnce.Do(func() {
		for i := len(r.closes) - 1; i >= 0; i-- {
			if r.closes[i]() != nil {
				r.closeErr = command.ErrUnavailable
			}
		}
		if r.gateway != nil {
			r.gateway.Close()
		}
	})
	return r.closeErr
}

// pool 在当前宿主内复用唯一业务池；领域授权仍在每次业务调用中执行。
func (r *runtimeResources) pool(ctx context.Context) (*gorm.DB, error) {
	if r.database != nil {
		return r.database, nil
	}
	db, closePool, err := platform.OpenRuntimeDatabaseWithLimits(
		ctx,
		r.cfg.DatabaseDSN,
		r.log,
		r.cfg.DatabaseMaxOpen,
		r.cfg.DatabaseMaxIdle,
		r.cfg.DatabaseMaxLifetime,
	)
	if err != nil {
		return nil, err
	}
	r.database = db
	r.closes = append(r.closes, closePool)
	return db, nil
}

func openRuntimeResources(ctx context.Context, cfg RuntimeSettings, log *zap.Logger) (out *runtimeResources, err error) {
	if log == nil || len(cfg.WrapKey) != 32 || len(cfg.RecoveryWrapKey) != 32 {
		return nil, command.ErrInvalid
	}
	defer finish(log, "resources_open", time.Now(), &err)
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	r := &runtimeResources{cfg: cfg, log: log, gateway: local.WhisperProvider{Logger: log}}
	r.codec, err = securedata.New(local.Keys{Key: cfg.WrapKey, Logger: log}, log)
	if err != nil {
		return nil, err
	}
	recovery, e := securedata.New(local.Keys{Key: cfg.RecoveryWrapKey, Logger: log}, log)
	if e != nil {
		return nil, e
	}
	r.journal, err = privacy.NewFileJournal(cfg.JournalFile, recovery, log, cfg.Tasks.JournalSnapshot)
	if err != nil {
		return nil, err
	}
	log.Info("本机密钥与词库审核依赖装配完成", zap.String("result", "success"))
	return r, nil
}

func (r *runtimeResources) check(ctx context.Context, db *gorm.DB) error {
	var schema bool
	if db.WithContext(ctx).Raw(`SELECT to_regclass('public.resource_feedback') IS NOT NULL AND to_regclass('public.resource_audits') IS NOT NULL AND to_regclass('public.interaction_block_policy') IS NOT NULL AND to_regclass('public.whisper_capsules') IS NOT NULL AND EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid=to_regclass('public.whisper_notification_refs') AND attname='suppressed' AND NOT attisdropped) AND to_regprocedure('public.clear_held_whisper_comment(bytea,uuid,jsonb)') IS NOT NULL`).
		Scan(&schema).
		Error != nil ||
		!schema {
		return command.ErrUnavailable
	}
	enabled, e := blockpolicy.Enabled(ctx, db)
	if e != nil {
		return e
	}
	if r.cfg.Enabled && !enabled {
		return command.ErrUnavailable
	}

	return nil
}

// shareSchema 在对外提供分享配置和取码前检查线上指针，未发布时允许内置版。
func shareSchema(ctx context.Context, db *gorm.DB) error {
	var ready bool
	err := db.WithContext(ctx).Raw(`SELECT EXISTS (
		SELECT 1 FROM public.share_config_state s
		LEFT JOIN public.share_config_releases r ON r.revision = s.live_revision
		WHERE s.live_revision IS NULL OR r.schema_version = 1
	)`).Scan(&ready).Error
	if err != nil || !ready {
		return command.ErrUnavailable
	}
	return nil
}

// screeningSchema 在处理任务盒写入或领取之前确认重试列存在，启动过程不执行迁移。
func screeningSchema(ctx context.Context, db *gorm.DB) error {
	if migration.CheckScreeningSchema(db.WithContext(ctx)) != nil {
		return command.ErrUnavailable
	}
	return nil
}

// apiContentSchema 仅对提供公开素材、分享和投稿二维码的 API 检查其数据库依赖。
func apiContentSchema(ctx context.Context, db *gorm.DB) error {
	if err := screeningSchema(ctx, db); err != nil {
		return err
	}
	if err := shareSchema(ctx, db); err != nil {
		return err
	}
	if err := learningSchema(ctx, db); err != nil {
		return err
	}
	var ready bool
	err := db.WithContext(ctx).Raw(`SELECT
		to_regprocedure('public.admin_wish_support_count(uuid)') IS NOT NULL
		AND to_regprocedure('public.admin_whisper_hug_count(uuid,timestamptz)') IS NOT NULL
		AND to_regprocedure('public.admin_whisper_has_alias(text,uuid)') IS NOT NULL
		AND to_regclass('public.resource_submission_qr') IS NOT NULL`).Scan(&ready).Error
	if err != nil || !ready {
		return command.ErrUnavailable
	}
	return nil
}

// learningSchema 让资料查询与账号清理在目录、归属字段或统计函数缺失时拒绝就绪。
func learningSchema(ctx context.Context, db *gorm.DB) error {
	var ready bool
	err := db.WithContext(ctx).Raw(`SELECT
		to_regclass('public.learning_colleges') IS NOT NULL
		AND to_regclass('public.learning_teachers') IS NOT NULL
		AND to_regclass('public.learning_courses') IS NOT NULL
		AND to_regclass('public.learning_offerings') IS NOT NULL
		AND to_regclass('public.learning_offering_comments') IS NOT NULL
        AND to_regclass('public.learning_course_comments') IS NOT NULL
        AND to_regclass('public.deletion_object_items') IS NOT NULL
        AND to_regclass('public.student_media_reservations') IS NOT NULL
        AND EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid=to_regclass('public.deletion_jobs') AND attname='recovery_round' AND NOT attisdropped)
        AND EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass('public.deletion_jobs')
            AND conname='account_manifest_before_verification' AND convalidated)
		AND (SELECT count(*) FROM pg_attribute WHERE attrelid=to_regclass('public.report_types') AND attname IN ('scope','sort_order') AND NOT attisdropped)=2
		AND EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid=to_regclass('public.display_dictionaries') AND attname='strict_course_reports' AND NOT attisdropped)
		AND to_regclass('public.learning_entries') IS NOT NULL
		AND to_regclass('public.learning_entry_categories') IS NOT NULL
		AND (SELECT count(*) FROM pg_attribute WHERE attrelid=to_regclass('public.learning_applications') AND attname IN ('offering_id','credit_decision') AND NOT attisdropped)=2
        AND (SELECT count(*) FROM pg_attribute WHERE attrelid=to_regclass('public.learning_courses') AND attname IN ('credits','credit_category') AND NOT attisdropped)=2
        AND to_regclass('public.learning_style_intents') IS NOT NULL
        AND to_regclass('public.learning_style_votes') IS NOT NULL
		AND (SELECT count(*) FROM pg_catalog.pg_attribute
			WHERE attrelid=to_regclass('public.resource_materials')
			AND attname IN ('course_id','offering_id','kind') AND NOT attisdropped)=3
		AND EXISTS (SELECT 1 FROM pg_catalog.pg_attribute
			WHERE attrelid=to_regclass('public.resource_categories')
			AND attname='is_course' AND NOT attisdropped)
		AND EXISTS (SELECT 1 FROM pg_catalog.pg_attribute
			WHERE attrelid=to_regclass('public.resource_feedback')
			AND attname='kind' AND NOT attisdropped AND NOT attnotnull)
		AND to_regprocedure('public.learning_style_summary(uuid)') IS NOT NULL
		AND to_regprocedure('public.resource_feedback_summary(uuid[])') IS NOT NULL`).Scan(&ready).Error
	if err != nil || !ready {
		return command.ErrUnavailable
	}
	return nil
}

func (r *runtimeResources) rules(ctx context.Context, db *gorm.DB) error {
	var count int64
	// head代次用于并发控制，快照版本用于资源状态；发布后两者无需相等。
	// 准入只接受自定义及内置词库生效指针实际引用的已发布快照，不接受草案或归档版本。
	if e := db.WithContext(ctx).Raw("SELECT count(*) FROM public.wordlist_heads h JOIN public.wordlist_versions v ON v.id=h.effective_id AND v.type=h.kind WHERE h.kind IN ('crisis','school','ordinary_violation','builtin') AND v.status='published'").
		Scan(&count).
		Error; e != nil || count != 4 {
		return command.ErrUnavailable
	}
	return nil
}

func (r *runtimeResources) privacyConfig() privacy.Config {
	return privacy.Config{
		Command:    command.Config(r.cfg.Command),
		Key:        r.cfg.PrivacyKey,
		ReceiptTTL: r.cfg.Command.ReceiptTTL,
		RetryDelay: r.cfg.Tasks.ScanInterval,
		Redactor:   r.gateway,
	}
}
