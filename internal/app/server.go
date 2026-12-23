package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/redis/contentcache"
	"github.com/calm195/liyuanci-backend-go/internal/config"
	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/platform"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// ServerOptions 由命令行入口传入，只描述宿主行为；配置仍只从显式YAML读取。
type ServerOptions struct {
	ConfigFile         string
	Check, CheckConfig bool
	MediaRelay         bool
}

// RunServer 装配并运行HTTP宿主；离线检查不打开任何外部依赖。
// ctx由入口的信号控制，取消后先等待请求结束，再逆序释放业务池、供应商和共享客户端。
// 本函数不迁移数据库、不初始化账号，也不替换历史密钥或删除意图。
func RunServer(ctx context.Context, options ServerOptions) (err error) {
	if options.Check && options.CheckConfig {
		return errors.New("检查模式不能同时指定")
	}
	cfg, err := config.Load(options.ConfigFile)
	if err != nil {
		return err
	}
	if (options.Check || options.CheckConfig) && cfg.Mode == "foundation" {
		return errors.New("依赖诊断必须显式提供业务配置")
	}
	log, err := platform.NewLogger(cfg.Log.Level)
	if err != nil {
		return fmt.Errorf("日志级别配置失败：%w", err)
	}
	// Sync 在资源清理后执行，确保最后的生命周期日志也被刷新。
	// 无缓冲的标准输出可能不支持 fsync，此时没有待刷新的缓冲日志。
	defer func() { _ = log.Sync() }()
	defer finish(log, "server_run", time.Now(), &err)
	if options.MediaRelay {
		if options.Check || options.CheckConfig {
			return errors.New("转发模式不能与检查模式同时指定")
		}
		return runMediaRelay(ctx, cfg, log)
	}
	// 先完成各运行模式的配置投影与校验，离线诊断到此阶段不访问外部依赖。
	var businessSettings *config.Business
	if cfg.Mode == "business" {
		settings := cfg.Business
		e := config.ValidateBusiness(settings, cfg.Environment, "api")
		if e != nil {
			return errors.New("完整业务配置无效或必需凭据缺失")
		}
		businessSettings = &settings
		cfg.Database.DSN = settings.Runtime.DatabaseDSN
	}
	var whisperSettings *RuntimeSettings
	if cfg.Mode == "whispers" || cfg.Mode == "development" && cfg.Whispers.Enabled {
		settings, e := config.ValidateWhispers(cfg.Whispers, cfg.Environment)
		if e != nil {
			return errors.New("树洞运行配置无效或启用被禁止")
		}
		whisperSettings = &settings
		if cfg.Mode != "development" {
			cfg.Database.DSN = settings.DatabaseDSN
		}
	}
	var development *DevelopmentSettings
	if cfg.Mode == "development" {
		settings, e := developmentSettings(cfg)
		if e != nil {
			log.Error("开发业务配置读取失败")
			return errors.New("开发业务配置读取失败")
		}
		development = &settings
		// 开发业务进程的共享健康连接也使用业务运行身份，不能保留探针管理员连接。
		cfg.Database.DSN = settings.DatabaseDSN
	}
	if options.CheckConfig {
		log.Info("业务配置诊断完成", zap.String("result", "success"))
		return nil
	}
	// 从这里开始获取运行资源；后注册的业务依赖先关闭，共享资源最后释放。
	startup, cancel := context.WithTimeout(ctx, 10*time.Second)
	host := cfg
	if businessSettings != nil && cfg.Database.ReuseAPIPool {
		// 完整业务模式使用 BusinessAPI.Ready 与业务池。其他模式保留独立探活。
		host.Database.Driver = ""
	}
	resources, err := platform.Open(startup, host)
	cancel()
	if err != nil {
		// 客户端错误可能包含凭据，因此这里只记录操作结果。
		log.Error("资源初始化失败")
		return errors.New("资源初始化失败")
	}
	log.Info("资源初始化完成",
		zap.Bool("database_enabled", resources.DB != nil),
		zap.Bool("redis_enabled", resources.Redis != nil),
	)
	defer closeServerResource(log, "shared_resources_close", resources.Close, &err)
	var whisperAPI *WhisperAPI
	var businessAPI *BusinessAPI
	var publicContent *PublicContentOptions
	if development != nil || whisperSettings != nil {
		publicContent = &PublicContentOptions{imageBudget: imageinput.NewSharedBudget(cfg.Content.ImageWorkers), Cache: contentcache.NewPublic(resources.Redis, cfg.Content.CacheTTL, cfg.Environment, cfg.Content.WishCandidates, log)}
	}
	router := httpapi.New(log, func(ctx context.Context) error {
		if whisperAPI != nil {
			return whisperAPI.Ready(ctx)
		}
		if err := resources.Ready(ctx); err != nil {
			return err
		}
		return errors.New("学生认证与密钥就绪检查尚未实现")
	})
	if businessSettings != nil {
		initCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		app, e := OpenBusiness(initCtx, *businessSettings, cfg.Environment, resources.Redis, log, cfg.Content)
		cancel()
		if e != nil {
			return errors.New("完整业务依赖装配失败")
		}
		businessAPI = app
		defer closeServerResource(log, "business_api_close", app.Close, &err)
		router = app.Router
		publicContent = app.publicContent
	}
	if cfg.Mode == "development" {
		initCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		businessRouter, closeBusiness, e := OpenDevelopment(initCtx, cfg.Environment, *development, resources.Redis, log, func(checkCtx context.Context) error {
			// 本地业务允许数据库轮询，就绪检查只覆盖实际装配依赖。
			// 开发宿主仍检查业务池，树洞存在时继续检查其真实装配依赖。
			if development.LocalTest {
				if resources.Redis == nil {
					return errors.New("本地共享限流不可用")
				}
				if e := resources.Redis.Ping(checkCtx).Err(); e != nil {
					return e
				}
			} else if e := resources.Ready(checkCtx); e != nil {
				return e
			}
			if whisperAPI != nil {
				return whisperAPI.Ready(checkCtx)
			}
			return nil
		}, publicContent)
		cancel()
		if e != nil {
			log.Error("开发业务装配失败，请显式初始化数据库和凭据")
			return errors.New("开发业务装配失败")
		}
		defer closeServerResource(log, "development_api_close", closeBusiness, &err)
		router = businessRouter
	}
	if whisperSettings != nil {
		initCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		app, e := OpenWhispers(initCtx, *whisperSettings, resources.Redis, log)
		cancel()
		if e != nil {
			return errors.New("树洞依赖装配失败")
		}
		defer closeServerResource(log, "whisper_api_close", app.Close, &err)
		if e = app.configureWeChat(cfg.Business.WeChatAppID, cfg.Business.WeChatSecret, publicContent); e != nil {
			return errors.New("悄悄话微信内容安全装配失败")
		}
		whisperAPI = app
		publicContent.AttachWhispers(app)
		if cfg.Mode == "whispers" {
			rate, rateErr := contentRate(resources.Redis, app.runtime.database, whisperSettings.RateKey, cfg.Content)
			if rateErr != nil {
				return errors.New("内容接口限流装配失败")
			}
			router.Use(rate, contentInvalidation(publicContent))
			if e = router.SetTrustedProxies(cfg.Content.TrustedProxies); e != nil {
				return errors.New("内容接口可信代理配置无效")
			}
		}
		if e = app.Register(router); e != nil {
			return errors.New("树洞路由装配失败")
		}
		if e = publicContent.RegisterWhisperOnly(router); e != nil {
			return errors.New("热点榜单路由装配失败")
		}
	}
	// 依赖诊断复用真实装配，但不绑定监听端口，也不进入服务循环。
	if options.Check {
		checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if development != nil {
			if err := CheckCardWorker(checkCtx, *development, log); err != nil {
				log.Error("开发工作进程诊断失败")
				return errors.New("开发工作进程诊断失败")
			}
		}
		if whisperAPI != nil && whisperAPI.Ready(checkCtx) != nil {
			return errors.New("树洞依赖诊断失败")
		}
		if businessAPI != nil && businessAPI.Ready(checkCtx) != nil {
			return errors.New("完整业务依赖诊断失败")
		}
		log.Info("业务依赖诊断完成", zap.String("result", "success"))
		return nil
	}
	if resources.DB != nil {
		defer startTelemetry(ctx, resources.DB, log, "host", "", false)()
	}
	if businessAPI != nil {
		defer startTelemetry(ctx, businessAPI.runtime.database, log, "api", businessSettings.Runtime.JournalFile, false)()
	}
	if whisperAPI != nil {
		defer startTelemetry(ctx, whisperAPI.runtime.database, log, "whisper_api", whisperSettings.JournalFile, false)()
	}
	if publicContent != nil {
		warmCtx := command.WithTaskBoxPauses(ctx, command.TaskBoxPauses(cfg.Business.TaskBox))
		stopWarm := startContentWarm(warmCtx, log, cfg.Content.CacheTTL, publicContent.Warm)
		defer stopWarm()
	}
	server := &http.Server{
		Addr: cfg.Server.Address,
		// 后台独立入口可用不等于学生认证/密钥已就绪，readyz仍按整体业务依赖失败关闭。
		Handler:           listHandler(router, cfg.Content),
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       cfg.Server.ReadTimeout,
		WriteTimeout:      cfg.Server.WriteTimeout,
		IdleTimeout:       60 * time.Second,
	}
	return serveHTTP(ctx, server, cfg.Server.ShutdownTimeout, log)
}

// 列表策略仅作用于约定的 GET 入口，详情、命令和未单独开启的后台调用沿用旧路径。
func listHandler(next http.Handler, c config.Content) http.Handler {
	enabled := map[string]bool{
		"/api/v1/admin/task-box-reviews": c.BatchBoxReviews,
		"/api/v1/admin/content/wishes":   c.BatchAdminSearch,
		"/api/v1/wishes":                 c.BatchWishes,
		"/api/v1/stories":                c.BatchStories,
		"/api/v1/me/wishes":              c.BatchOwn,
		"/api/v1/me/applications":        c.BatchApplications,
		"/api/v1/whispers/posts":         c.BatchWhispers,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && enabled[r.URL.Path] {
			r = r.WithContext(contentquery.WithBatch(r.Context()))
		}
		next.ServeHTTP(w, r)
	})
}
