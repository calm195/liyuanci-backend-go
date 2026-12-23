package app

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/gateway"
	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/adapters/redis/authrate"
	"github.com/calm195/liyuanci-backend-go/internal/adapters/redis/contentcache"
	"github.com/calm195/liyuanci-backend-go/internal/config"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
	"github.com/calm195/liyuanci-backend-go/internal/modules/chat"
	"github.com/calm195/liyuanci-backend-go/internal/modules/collectionevent"
	"github.com/calm195/liyuanci-backend-go/internal/modules/identity"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
	"github.com/calm195/liyuanci-backend-go/internal/modules/safety"
	"github.com/calm195/liyuanci-backend-go/internal/modules/studentauth"
	"github.com/calm195/liyuanci-backend-go/internal/modules/studentcard"
	"github.com/calm195/liyuanci-backend-go/internal/modules/verification"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// BusinessAPI 组合共享运行资源、树洞与完整业务服务；各岗位仍由领域授权隔离。
type BusinessAPI struct {
	runtime       *apiRuntime
	whispers      *whisperServices
	Router        *gin.Engine
	cfg           config.Business
	gateway       objectGateway
	keys          *local.IdentityKeys
	identityDB    *gorm.DB
	publicContent *PublicContentOptions
}

// OpenBusiness 装配本机密钥、词库审核及显式外部对象适配器；全部配置、结构、恢复、资料及依赖检查通过后才返回可监听路由。
func OpenBusiness(ctx context.Context, cfg config.Business, environment string, client redis.UniversalClient, log *zap.Logger, contentOptions ...config.Content) (out *BusinessAPI, err error) {
	if log == nil || config.ValidateBusiness(cfg, environment, "api") != nil {
		return nil, command.ErrInvalid
	}
	defer finish(log, "business_open", time.Now(), &err)
	a, whispers, e := openAPIComponents(ctx, cfg.Runtime, client, log)
	if e != nil {
		return nil, e
	}
	defer func() {
		if err != nil {
			_ = a.close()
		}
	}()
	b := &BusinessAPI{
		runtime:  a,
		whispers: whispers,
		cfg:      cfg,
		keys: &local.IdentityKeys{
			WrapKey:   cfg.Runtime.WrapKey,
			LookupKey: cfg.LookupKey,
			Logger:    log,
		},
	}
	// 腾讯云按私有YAML显式装配；未配置时对象读写和图片审核均不可用。
	b.gateway, e = openObjectGateway(cfg.Runtime, max(cfg.Card.MaxBytes*2+65536, 20<<20), log)
	if e != nil {
		return nil, e
	}
	if b.gateway != nil {
		a.r.closes = append(a.r.closes, func() error {
			b.gateway.Close()
			return nil
		})
	}
	student, e := a.r.pool(ctx)
	if e != nil {
		return nil, e
	}
	adminDB, e := a.r.pool(ctx)
	if e != nil {
		return nil, e
	}
	b.identityDB = student
	if e = b.Ready(ctx); e != nil {
		return nil, e
	}
	store, e := identity.New(student, a.r.codec, b.keys, log)
	if e != nil {
		return nil, e
	}
	limiter, e := authrate.New(client, cfg.LoginWindow, cfg.LoginLimit)
	if e != nil {
		return nil, e
	}
	secret, e := config.ValidateSecret(cfg.WeChatSecret, 16)
	if e != nil {
		return nil, e
	}
	httpClient := &http.Client{
		Timeout:       cfg.Runtime.ProviderTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	a.r.closes = append(a.r.closes, func() error {

		httpClient.CloseIdleConnections()
		return nil
	})
	exchange, e := gateway.NewWeChat(httpClient, cfg.WeChatAppID, secret, log)
	if e != nil {
		return nil, e
	}
	publicText := wechatPublicText(a.r.codec, exchange)
	media, e := newWeChatMedia(cfg.WeChatMedia, cfg.WeChatAppID, exchange, student, client, a.r.codec, log)
	if e != nil {
		return nil, e
	}
	whispers.setPublicTextCheck(publicText)
	if b.gateway != nil {
		if media != nil {
			whispers.service.SetImages(b.gateway, imageScanner(b.gateway), media.checkWhisper)
		} else {
			whispers.service.SetImages(b.gateway, nil, nil)
		}
	}
	cmd := command.Config(cfg.Runtime.Command)
	pconf := a.r.privacyConfig()
	econf := pconf
	econf.Key = cfg.Runtime.EvidenceKey
	contentCfg := contentSettings(contentOptions)
	b.publicContent = &PublicContentOptions{imageBudget: imageinput.NewSharedBudget(contentCfg.ImageWorkers), Cache: contentcache.NewPublic(client, contentCfg.CacheTTL, environment, contentCfg.WishCandidates, log), shareCodes: exchange}
	rate, e := contentRate(client, a.database, cfg.SessionKey, contentCfg)
	if e != nil {
		return nil, e
	}
	var directUploads *httpapi.MediaUploads
	if cfg.Runtime.Tencent.Enabled {
		store, ok := b.gateway.(httpapi.MediaUploadStore)
		if !ok {
			return nil, command.ErrInvalid
		}
		quota, err := authrate.NewScoped(client, "media-upload:", time.Minute, 18)
		if err != nil {
			return nil, err
		}
		directUploads = &httpapi.MediaUploads{
			Store:               store,
			Key:                 cfg.Runtime.ReceiptKey,
			Allow:               quota.Allow,
			PreparationDisabled: !cfg.Runtime.Tencent.DirectUploads,
		}
	}
	router, e := newServiceRouter(ServiceDependencies{

		PublicContent:      b.publicContent,
		StudentDB:          student,
		ReviewDB:           a.database,
		WishDB:             a.database,
		CrisisDB:           a.database,
		PrivacyDB:          a.database,
		EvidenceDeletionDB: a.database,

		DeletionJournal: a.r.journal,
		Logger:          log,
		Ready:           b.Ready,
		Exchange:        exchange,
		ShareCodes:      exchange,
		PublicText:      publicText,
		PublicImage:     media.checkWish,
		Media:           media,
		MediaUploads:    directUploads,
		Identity:        store,
		Limiter:         limiter,
		Codec:           a.r.codec,
		Objects:         objectStore(b.gateway),
		Scanner:         imageScanner(b.gateway),
		Rules:           local.SchoolRules{Logger: log},
		Grades:          businessGrades{cfg.Runtime},
	}, ServiceConfig{
		CollectionEvents:       &collectionevent.Config{ExternalDomains: cfg.EventExternalDomains, PauseSubmissions: cfg.PauseEventSubmissions},
		GuideSubmissionsPaused: &cfg.PauseGuideSubmissions,
		TaskBox:                command.TaskBoxPauses(cfg.TaskBox),

		Auth: studentauth.Config{
			ProfileGrades: businessGrades{cfg.Runtime}.options,
			SessionTTL:    cfg.SessionTTL,
			ExchangeTTL:   cfg.ExchangeTTL,
			SessionKey:    cfg.SessionKey,
			Command:       cmd,
		},

		Card:         businessCardConfig(cfg),
		Verification: verification.Config{Command: cmd, ReceiptKey: cfg.VerificationKey, MaxCardBytes: historicalCardMaxBytes},

		Wish: &wish.ServiceConfig{Command: cmd, ReceiptKey: cfg.WishKey, MaxStoryBytes: cfg.MaxTextBytes},

		Chat: &chat.Config{Command: cmd, Key: chat.DeriveKey(cfg.WishKey), MaxBodyBytes: cfg.MaxTextBytes},

		Safety: &safety.Config{Command: cmd, Key: cfg.Runtime.SafetyKey, MaxTextBytes: cfg.MaxTextBytes},

		Resources: &resourceplaza.Config{Command: cmd, Key: resourceplaza.DeriveKey(cfg.Runtime.SafetyKey)},

		Moderation: &moderation.Config{Command: cmd, CursorKey: cfg.Runtime.GovernanceKey, MaxEntries: 2000, PauseVisibility: cfg.Runtime.PauseCommunityVisibility},

		Crisis: &moderation.Config{Command: cmd, CursorKey: cfg.CrisisKey, MaxEntries: 2000},

		Privacy:          &pconf,
		EvidenceDeletion: &econf,
	}, rate, contentInvalidation(b.publicContent))
	if e != nil {
		return nil, e
	}
	if e = router.SetTrustedProxies(contentCfg.TrustedProxies); e != nil {
		return nil, command.ErrInvalid
	}
	password, e := config.ValidateSecret(cfg.AdminCreatePassword, 12)
	if e != nil {
		return nil, e
	}
	admin, e := adminauth.New(
		adminDB,
		limiter,
		log,
		adminauth.Config{
			Command:        cmd,
			ReceiptKey:     cfg.AdminKey,
			SessionTTL:     cfg.AdminSessionTTL,
			CreatePassword: password,
		},
	)
	if e != nil {
		return nil, e
	}
	if e = httpapi.RegisterAdmin(router, admin); e != nil {
		return nil, e
	}
	httpapi.RegisterAdminCare(router, admin, legacyCare(cfg.Runtime))
	if e = httpapi.RegisterAdminDashboard(router, admin); e != nil {
		return nil, e
	}
	if e = whispers.register(router); e != nil {
		return nil, e
	}
	b.publicContent.attachWhisper(whispers.service)
	b.publicContent.registerAdminHot(router, admin)
	b.Router = router
	return b, nil
}

// Ready 检查结构、身份检索代次、正式资料及本机身份检索能力，不以healthz替代业务就绪。
func (b *BusinessAPI) Ready(ctx context.Context) error {
	if e := b.runtime.ready(ctx); e != nil {
		return e
	}
	if e := b.whispers.ready(ctx); e != nil {
		return e
	}
	if e := b.runtime.r.rules(ctx, b.runtime.database); e != nil {
		return e
	}
	if e := businessSchema(ctx, b.runtime.database); e != nil {
		return e
	}
	if e := apiContentSchema(ctx, b.runtime.database); e != nil {
		return e
	}
	if e := lookupReady(ctx, b.identityDB, b.keys); e != nil {
		return e
	}
	if _, e := businessResources(ctx, b.runtime.database, b.cfg.Runtime); e != nil {
		return e
	}
	return nil
}

// Close 在请求排空后释放完整业务拥有的共享资源，不关闭借用的Redis。
func (b *BusinessAPI) Close() error { return b.runtime.close() }

func businessSchema(ctx context.Context, db *gorm.DB) error {
	var ready bool
	if db.WithContext(ctx).Raw(`SELECT to_regclass('public.student_login_exchanges') IS NOT NULL AND to_regclass('public.student_card_payloads') IS NOT NULL AND to_regclass('public.resource_audits') IS NOT NULL AND EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid=to_regclass('public.penalties') AND attname='source_kind' AND NOT attisdropped)`).
		Scan(&ready).
		Error != nil ||
		!ready {
		return command.ErrUnavailable
	}
	return nil
}

func lookupReady(ctx context.Context, db *gorm.DB, g *local.IdentityKeys) error {
	var rows []entity.IdentityLookupKey
	if db.WithContext(ctx).Find(&rows).Error != nil || len(rows) != 2 {
		return command.ErrUnavailable
	}
	for _, row := range rows {
		if row.Purpose != "openid" && row.Purpose != "student_number" {
			return command.ErrUnavailable
		}
		refs := []string{row.CurrentRef}
		if row.PreviousRef != nil {
			refs = append(refs, *row.PreviousRef)
		}
		for _, ref := range refs {
			if ref != "local-lookup-v1" {
				return command.ErrUnavailable
			}
			probe, e := g.Digest(ctx, ref, row.Purpose, []byte("runtime-readiness-probe"))
			clear(probe)
			if e != nil {
				return e
			}
		}
	}
	return nil
}

// historicalCardMaxBytes 保留已受理学生卡的扫描与审核读取上限。
const historicalCardMaxBytes = 8 << 20

func businessCardConfig(c config.Business) studentcard.Config {
	return studentcard.Config{
		Command:     command.Config(c.Runtime.Command),
		ReceiptKey:  c.CardKey,
		DecodeSlots: c.Card.DecodeSlots,
		MaxBytes:    c.Card.MaxBytes,
		MaxPixels:   c.Card.MaxPixels,
		Lease:       c.Card.Lease,
		RetryDelay:  c.Card.RetryDelay,
		MaxAttempts: c.Card.MaxAttempts,
	}
}

func businessResources(ctx context.Context, db *gorm.DB, cfg RuntimeSettings) (ResourcesFile, error) {
	r, e := runtimeCareResources(ctx, db, cfg)
	if e != nil || !moderation.CareResourcesReady(r.Care) || r.Catalog.Grades.Version == nil || len(r.Catalog.Grades.Items) == 0 ||
		r.Catalog.Help.Status != "ready" ||
		r.Catalog.Help.Version == nil ||
		r.Catalog.Help.VerifiedAt == nil ||
		len(r.Catalog.Help.Items) == 0 {
		return ResourcesFile{}, command.ErrUnavailable
	}
	return r, nil
}

type businessGrades struct{ cfg RuntimeSettings }

func (g businessGrades) options(ctx context.Context) []studentauth.GradeOption {
	r, err := loadResources(ctx, g.cfg)
	if err != nil {
		return nil
	}
	options := make([]studentauth.GradeOption, 0, len(r.Catalog.Grades.Items))
	for _, item := range r.Catalog.Grades.Items {
		options = append(options, studentauth.GradeOption{Code: item.Code, Label: item.Label})
	}
	return options
}

// Label 返回当前年级字典中的展示文字。
func (g businessGrades) Label(ctx context.Context, code string) string {
	for _, item := range g.options(ctx) {
		if item.Code == code {
			return item.Label
		}
	}
	return ""
}

// Allows 按当前已核验资源校验年级，资料读取失败不能放行新输入。
func (g businessGrades) Allows(ctx context.Context, value string) (bool, error) {
	r, e := loadResources(ctx, g.cfg)
	if e != nil || len(r.Catalog.Grades.Items) == 0 {
		return false, command.ErrUnavailable
	}
	for _, item := range r.Catalog.Grades.Items {
		if item.Code == value {
			return true, nil
		}
	}
	return false, nil
}

// ValidateVersion 使用与悄悄话相同的受控年级资源，先复核版本再检查所选编码。
func (g businessGrades) ValidateVersion(ctx context.Context, version int64, grade string) error {
	r, err := loadResources(ctx, g.cfg)
	if err != nil {
		return command.ErrUnavailable
	}
	dictionary := r.Catalog.Grades
	if dictionary.Version == nil || len(dictionary.Items) == 0 {
		return command.ErrModeUnavailable
	}
	if *dictionary.Version != version {
		return command.ErrDictionaryChanged
	}
	if grade == "" {
		return nil
	}
	for _, item := range dictionary.Items {
		if item.Code == grade {
			return nil
		}
	}
	return command.ErrInvalid
}
