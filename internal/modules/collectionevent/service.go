// Package collectionevent 管理首页运营曝光、活动渠道和站内投稿。
package collectionevent

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"
	gormlog "gorm.io/gorm/logger"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// Config 由宿主提供业务域名和回退开关。
type Config struct {
	ExternalDomains  []string
	PauseSubmissions bool
}

// StudentLookup 从已验证的学生会话返回本人内部标识。
type StudentLookup func(context.Context, *gorm.DB, string, time.Duration) (string, error)

// Service 使用共用命令引擎管理活动。
type Service struct {
	db            *gorm.DB
	engine        *command.Engine
	student       StudentLookup
	commandConfig command.Config
	domains       map[string]bool
	pause         bool
	secret        []byte
	logger        *zap.Logger
	objects       imageinput.PNGObjects
	scanner       ImageScanner
	slots         chan struct{}
	shareWordlist func(context.Context, *gorm.DB, []string) (bool, error)
}

// New 创建活动服务及游标签名配置。
func New(db *gorm.DB, logger *zap.Logger, cfg command.Config, feature Config, seed []byte, student StudentLookup) (*Service, error) {
	if student == nil {
		return nil, command.ErrInvalid
	}
	engine, err := command.New(db, logger, cfg)
	if err != nil {
		return nil, err
	}
	secret, err := securedata.LookupDigest(seed, "collection_event_private_inputs", "v1")
	if err != nil {
		return nil, err
	}
	domains := make(map[string]bool, len(feature.ExternalDomains))
	for _, domain := range feature.ExternalDomains {
		domain = strings.ToLower(strings.TrimSpace(domain))
		if !domainPattern.MatchString(domain) || net.ParseIP(domain) != nil {
			return nil, command.ErrInvalid
		}
		domains[domain] = true
	}
	return &Service{
		db:            db.Session(&gorm.Session{Logger: gormlog.Default.LogMode(gormlog.Silent)}),
		commandConfig: cfg, engine: engine, student: student, domains: domains, pause: feature.PauseSubmissions, secret: secret,
		logger: logger, slots: make(chan struct{}, 4),
	}, nil
}

// ImageScanner 同步审核运营上传的规范化图片，无需学生身份。
type ImageScanner interface {
	Scan(context.Context, []byte, string) (bool, error)
}

// SetBannerMedia 在 HTTP 注册前装配私有图片存储和审核能力。
func (s *Service) SetBannerMedia(objects imageinput.PNGObjects, scanner ImageScanner) {
	s.objects, s.scanner = objects, scanner
}

var domainPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
var articlePath = regexp.MustCompile(`^/s/[A-Za-z0-9_-]+$`)
var originalID = regexp.MustCompile(`^gh_[A-Za-z0-9_]{1,64}$`)

func httpsURL(value string) (*url.URL, bool) {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || !domainPattern.MatchString(strings.ToLower(u.Hostname())) ||
		(u.Host != u.Hostname() && u.Host != u.Hostname()+":443") || strings.ContainsAny(value, "\\ \t\r\n") {
		return nil, false
	}
	return u, true
}

func (s *Service) externalAllowed(value string) bool {
	u, ok := httpsURL(value)
	return ok && s.domains[strings.ToLower(u.Hostname())]
}

func formSpace(r rune) bool { return unicode.IsSpace(r) || r == '\ufeff' }

func trimArticleURL(value string) string { return strings.TrimFunc(value, formSpace) }

func articleAllowed(value string) bool {
	if strings.IndexFunc(value, func(r rune) bool {
		return formSpace(r) || r <= '\x1f' || r == '\x7f' || r == '\\'
	}) >= 0 {
		return false
	}
	decoded, err := url.PathUnescape(value)
	if err != nil || !utf8.ValidString(decoded) {
		return false
	}
	u, ok := httpsURL(value)
	if !ok || !strings.EqualFold(u.Hostname(), "mp.weixin.qq.com") {
		return false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return false
	}
	for _, key := range []string{"tempkey", "preview", "is_preview", "appmsg_token", "previewkey"} {
		if q.Has(key) {
			return false
		}
	}
	if articlePath.MatchString(u.EscapedPath()) {
		return true
	}
	if u.EscapedPath() != "/s" && u.EscapedPath() != "/mp/appmsg/show" {
		return false
	}
	for _, key := range []string{"__biz", "mid", "idx", "sn"} {
		if len(q[key]) != 1 || trimArticleURL(q.Get(key)) == "" {
			return false
		}
	}
	return true
}

func validID(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && parsed != uuid.Nil && parsed.String() == value
}

func validText(value string) bool {
	return value != "" && utf8.ValidString(value) && !strings.ContainsRune(value, '\x00')
}

func validStatus(value string) bool {
	return slices.Contains([]string{"pending", "processing", "accepted", "rejected"}, value)
}

func dbError(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return command.ErrNotFound
	}
	return err
}

func secretDigest(secret []byte, data []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}

// readStudent 持有与投稿命令相同的账号锁直到查询完成。读已提交隔离级别下，
// 等待中的投稿提交后才获取时间上界，随后各页使用相同的截止时间。
func (s *Service) readStudent(ctx context.Context, token, rid string, read func(*gorm.DB, string) error) (err error) {
	start := time.Now()
	defer func() {
		s.logger.Info("本人投稿读取完成", zap.String("request_id", rid), zap.Bool("success", err == nil), zap.Duration("duration", time.Since(start)))
	}()
	ctx, cancel := context.WithTimeout(ctx, s.commandConfig.Timeout)
	defer cancel()
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		id, e := s.student(ctx, db, token, s.commandConfig.LockTimeout)
		if e != nil {
			return e
		}
		return read(db, id)
	})
}

func (s *Service) admin(ctx context.Context, token, permission string, read func(*gorm.DB, command.Actor) error) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		actor, err := adminauth.AuthorizeCommunity(ctx, tx, token, permission)
		if err != nil {
			return err
		}
		return read(tx, actor)
	})
}

func (s *Service) adminCommand(ctx context.Context, token, key, rid, method, path, kind, permission string,
	request any, apply func(*command.Tx) (string, error), resolve func(*command.Tx, string) error) error {
	createBanner := kind == "collection.banner.configure" && method == "POST" && path == "/admin/home/banners"
	createEvent := kind == "collection.event.configure" && method == "POST" && path == "/admin/events"
	definition := command.Definition{
		Kind: kind, Method: method, ResourcePath: "/api/v1" + path, ActorKind: "admin",
		RetainReceipt: strings.HasPrefix(kind, "collection.asset.") ||
			kind == "collection.hero.configure" || kind == "collection.banner.delete" ||
			kind == "collection.event.delete" || createBanner || createEvent,
		RetainLegacyReceipt: createBanner || createEvent,
		Discover: func(context.Context, *gorm.DB, command.Subject) (command.Discovery, error) {
			return command.Discovery{}, nil
		},
		AdminPermission: func(ctx context.Context, tx *command.Tx) error {
			_, err := adminauth.AuthorizeCommunity(ctx, tx.DB(), token, permission)
			return err
		},
		Authorize: func(context.Context, *command.Tx) error { return nil },
		Apply:     func(_ context.Context, tx *command.Tx) (string, error) { return apply(tx) },
		Resolve:   func(_ context.Context, tx *command.Tx, id string) error { return resolve(tx, id) },
	}
	_, err := s.engine.Execute(ctx, definition, command.Input{Token: token, IdempotencyKey: key, RequestID: rid, Request: request})
	return err
}

// Page 提供同一筛选范围中的下一页游标。
type Page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

type cursor struct {
	Cutoff *time.Time `json:",omitempty"`
	Scope  string
	At     time.Time
	ID     string
}

func (s *Service) encodeCursor(value cursor) string {
	value.Scope = s.cursorScope(value.Scope)
	data, _ := json.Marshal(value)
	return base64.RawURLEncoding.EncodeToString(append(secretDigest(s.secret, data), data...))
}

func (s *Service) decodeCursor(value, scope string) (out cursor, err error) {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(raw) <= sha256.Size || len(raw) > 1024 {
		return out, command.ErrInvalid
	}
	signature, data := raw[:sha256.Size], raw[sha256.Size:]
	if !hmac.Equal(signature, secretDigest(s.secret, data)) ||
		json.Unmarshal(data, &out) != nil || !validID(out.ID) || out.Scope != s.cursorScope(scope) || out.At.IsZero() {
		return cursor{}, command.ErrInvalid
	}
	return out, nil
}

func (s *Service) cursorScope(scope string) string {
	return base64.RawURLEncoding.EncodeToString(secretDigest(s.secret, []byte(scope)))
}
