package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/gateway"
	"github.com/calm195/liyuanci-backend-go/internal/config"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/guide"
	"github.com/calm195/liyuanci-backend-go/internal/modules/identity"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

const (
	mediaSourcePath   = "/api/v1/wechat/media/source"
	mediaCallbackPath = "/api/v1/wechat/media/callback"
	mediaReviewTTL    = 35 * time.Minute
	mediaResultTTL    = 45 * time.Minute
)

// wechatMedia 协调受控取图、回调和图片审核状态落库。
type wechatMedia struct {
	store          redis.UniversalClient
	origin, prefix string
	push           *gateway.MediaPush
	start          func(context.Context, string, int, string) (string, error)
	identity       func(context.Context, string) ([]byte, error)
	active         func(context.Context, string) (bool, error)
	whisperResult  func(context.Context, string, string, string) error
	wishResult     func(context.Context, string, string, string) error
	guideBind      func(context.Context, string, string, string, string) error
	guideResult    func(context.Context, string, string) (bool, error)
	codec          *securedata.Codec
	log            *zap.Logger
	relayOwnership bool
}

type mediaInput struct {
	Owner    string
	Envelope securedata.Envelope
}

type mediaSubmission struct {
	Trace  string
	Source string
}

type mediaReviewTarget struct {
	kind    string
	Owner   string
	Image   string
	Job     string
	Attempt string
}

func newWeChatMedia(cfg config.WeChatMedia, appID string, provider *gateway.WeChat, db *gorm.DB,
	store redis.UniversalClient, codec *securedata.Codec, log *zap.Logger) (*wechatMedia, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if !cfg.Enabled() {
		return nil, nil
	}
	push, err := gateway.NewMediaPush(cfg.Token, appID, cfg.EncodingAESKey)
	if err != nil {
		return nil, err
	}

	return &wechatMedia{
		store: store, origin: cfg.Origin + cfg.SourcePrefix, prefix: mediaPrefix(appID, cfg.Token), relayOwnership: cfg.RelayAddress != "",
		push: push, start: provider.StartImageCheck, codec: codec, log: log,
		identity: func(ctx context.Context, account string) ([]byte, error) {
			return identity.ReadOpenID(ctx, db, codec, account)
		},
		whisperResult: func(ctx context.Context, owner, id, state string) error {
			return whisper.RecordImageReview(ctx, db, owner, id, state)
		},
		wishResult: func(ctx context.Context, owner, id, state string) error {
			return wish.RecordImageReview(ctx, db, owner, id, state)
		},
		guideBind: func(ctx context.Context, owner, image, attempt, trace string) error {
			return guide.BindImageReview(ctx, db, owner, image, attempt, trace)
		},
		guideResult: func(ctx context.Context, trace, decision string) (bool, error) {
			return guide.RecordImageReview(ctx, db, trace, decision)
		},
		active: func(ctx context.Context, account string) (bool, error) {
			var row entity.Account
			err := db.WithContext(ctx).Select("id").Where("id=? AND lifecycle='active'", account).Take(&row).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return false, nil
			}
			return err == nil, err
		},
	}, nil
}

// check 在业务模块持有上传租约时调用。预约编号和内容摘要共同绑定最终可安装的字节。
func (m *wechatMedia) check(ctx context.Context, account, reservation string, scene int, image []byte) error {
	return m.checkImage(ctx, account, reservation, scene, image, nil)
}

func (m *wechatMedia) checkWhisper(ctx context.Context, account, reservation string, scene int, image []byte) error {
	return m.checkImage(ctx, account, "whisper:"+reservation, scene, image, &mediaReviewTarget{kind: "whisper", Owner: account, Image: reservation})
}

func (m *wechatMedia) checkGuide(ctx context.Context, account, reservation string, scene int, image []byte) error {
	parts := strings.Split(reservation, ":")
	if len(parts) != 3 || parts[0] != "guide" {
		return command.ErrInvalid
	}
	return m.checkImage(ctx, account, reservation, scene, image, &mediaReviewTarget{
		kind: "guide", Owner: account, Image: parts[1], Attempt: parts[2],
	})
}

func (m *wechatMedia) checkWish(ctx context.Context, account, reservation string, scene int, image []byte) error {
	if strings.HasPrefix(reservation, "task_box:") {
		// 反馈附件在确认时读取最新检测结果，不写入普通心愿配图表。
		return m.check(ctx, account, reservation, scene, image)
	}
	// 复用旧心愿的任务键和回调结果，切换前已预约的图片可以用原键续办。
	return m.checkImage(ctx, account, reservation, scene, image, &mediaReviewTarget{kind: "wish", Owner: account, Image: reservation})
}

func (m *wechatMedia) checkImage(ctx context.Context, account, reservation string, scene int, image []byte, target *mediaReviewTarget) (err error) {
	if m == nil {
		return command.ErrUnavailable
	}
	start := time.Now()
	defer func() {
		result := "pass"
		if err != nil {
			result = err.Error()
		}
		m.log.Info("微信图片检测检查完成", zap.Int("scene", scene), zap.String("result", result), zap.Duration("duration", time.Since(start)))
	}()
	digest := sha256.Sum256(image)
	key := m.prefix + "job:" + strconv.Itoa(scene) + ":" + reservation + ":" + hex.EncodeToString(digest[:])
	if target != nil {
		target.Job = key
	}
	value, err := m.store.Get(ctx, key).Bytes()
	if err == nil {
		var submitted mediaSubmission
		if json.Unmarshal(value, &submitted) != nil || submitted.Trace == "" || submitted.Source == "" {
			return command.ErrUnavailable
		}
		if err := m.bindImage(ctx, submitted.Trace, target); err != nil {
			return err
		}
		return m.readResult(ctx, key, submitted)
	}
	if !errors.Is(err, redis.Nil) {
		return command.ErrUnavailable
	}
	return m.submit(ctx, key, account, scene, image, target)
}

func (m *wechatMedia) submit(ctx context.Context, key, account string, scene int, image []byte, target *mediaReviewTarget) error {
	openID, err := m.identity(ctx, account)
	if err != nil {
		return command.ErrUnavailable
	}
	defer clear(openID)
	source := uuid.NewString()
	envelope, err := m.codec.Encrypt(ctx, mediaBinding(source), image)
	if err != nil {
		return command.ErrUnavailable
	}
	encoded, err := json.Marshal(mediaInput{Owner: account, Envelope: envelope})
	if err != nil || m.store.Set(ctx, m.prefix+"input:"+source, encoded, mediaReviewTTL).Err() != nil {
		return command.ErrUnavailable
	}
	query := url.Values{"id": {source}}
	trace, err := m.start(ctx, string(openID), scene, m.origin+mediaSourcePath+"?"+query.Encode())
	if err != nil {
		// 超时可能已被微信受理，临时密文也会按有效期自动删除。
		return err
	}
	submitted := mediaSubmission{Trace: trace, Source: source}
	encodedJob, err := json.Marshal(submitted)
	if err != nil {
		return command.ErrUnavailable
	}
	stored, err := m.storeJob(ctx, key, encodedJob, trace, target)
	if err != nil {
		return command.ErrUnavailable
	}
	if !stored {
		return command.ErrMediaReviewPending
	}
	// 建立回调至临时取图的索引，确认终态后可立即清理密文。
	_ = m.store.Set(ctx, m.prefix+"source:"+trace, source, mediaReviewTTL).Err()
	// 回调可能早于提交响应到达，先读取当前 trace 的结果。
	return m.readResult(ctx, key, submitted)
}

func (m *wechatMedia) readResult(ctx context.Context, jobKey string, submitted mediaSubmission) error {
	result, err := m.store.Get(ctx, m.prefix+"result:"+submitted.Trace).Result()
	if errors.Is(err, redis.Nil) {
		return command.ErrMediaReviewPending
	}
	if err != nil {
		return command.ErrUnavailable
	}
	_ = m.store.Del(ctx, m.prefix+"input:"+submitted.Source, m.prefix+"source:"+submitted.Trace).Err()
	switch result {
	case "pass":
		return nil
	case "risky":
		return command.ErrContentViolation
	case "review":
		return command.ErrContentReview
	default:
		// 供应商技术故障仅释放本次任务引用，后续重试重新送检。
		_ = m.store.Del(ctx, jobKey).Err()
		return command.ErrUnavailable
	}
}

func mediaBinding(id string) securedata.Binding {
	return securedata.Binding{Purpose: "wechat_media_input", ObjectID: id, Version: 1}
}

func (m *wechatMedia) source(ctx context.Context, id string) ([]byte, error) {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.Version() != 4 || parsed.String() != id {
		return nil, command.ErrNotFound
	}
	raw, err := m.store.Get(ctx, m.prefix+"input:"+id).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, command.ErrNotFound
	}
	if err != nil {
		return nil, command.ErrUnavailable
	}
	var input mediaInput
	if json.Unmarshal(raw, &input) != nil {
		return nil, command.ErrUnavailable
	}
	active, err := m.active(ctx, input.Owner)
	if err != nil {
		return nil, command.ErrUnavailable
	}
	if !active {
		return nil, command.ErrNotFound
	}
	return m.codec.Decrypt(ctx, mediaBinding(id), input.Envelope)
}

func (m *wechatMedia) record(ctx context.Context, trace, decision string) error {
	if m.guideResult != nil {
		// 攻略以业务库追踪号处理回调，临时缓存清除后仍能找到原图片。
		if _, err := m.guideResult(ctx, trace, decision); err != nil {
			return err
		}
	}
	// 同一 trace 的终态只写一次，重复回调不能改变已确认的结论。
	if err := m.store.SetNX(ctx, m.prefix+"result:"+trace, decision, mediaResultTTL).Err(); err != nil {
		return err
	}
	index := m.prefix + "source:" + trace
	if source, err := m.store.Get(ctx, index).Result(); err == nil {
		_ = m.store.Del(ctx, m.prefix+"input:"+source, index).Err()
	}
	if m.whisperResult != nil {
		if err := m.persistImageResult(ctx, "whisper", trace, m.whisperResult); err != nil {
			return err
		}
	}
	if m.wishResult != nil {
		return m.persistImageResult(ctx, "wish", trace, m.wishResult)
	}
	return nil
}

func (m *wechatMedia) bindImage(ctx context.Context, trace string, target *mediaReviewTarget) error {
	if target == nil {
		return nil
	}
	raw, err := json.Marshal(target)
	if err != nil || m.store.SetNX(ctx, m.prefix+target.kind+":"+trace, raw, mediaResultTTL).Err() != nil {
		return command.ErrUnavailable
	}
	return nil
}

func (m *wechatMedia) persistImageResult(ctx context.Context, kind, trace string, record func(context.Context, string, string, string) error) error {
	raw, err := m.store.Get(ctx, m.prefix+kind+":"+trace).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil
	}
	var target mediaReviewTarget
	if err != nil || json.Unmarshal(raw, &target) != nil {
		return command.ErrUnavailable
	}
	job, err := m.store.Get(ctx, target.Job).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil
	}
	var submitted mediaSubmission
	if err != nil || json.Unmarshal(job, &submitted) != nil {
		return command.ErrUnavailable
	}
	if submitted.Trace != trace {
		return nil
	}
	decision, err := m.store.Get(ctx, m.prefix+"result:"+trace).Result()
	if err != nil {
		return command.ErrUnavailable
	}
	switch decision {
	case "pass":
		return record(ctx, target.Owner, target.Image, "approved")
	case "review":
		// 心愿继续要求图片明确通过，两类既有内容安全策略分别沿用。
		if kind == "wish" {
			return record(ctx, target.Owner, target.Image, "rejected")
		}
		return record(ctx, target.Owner, target.Image, "approved")
	case "risky":
		return record(ctx, target.Owner, target.Image, "rejected")
	}
	return nil
}

func mediaPrefix(appID, token string) string {
	namespace := sha256.Sum256([]byte(appID + "\x00" + token))
	return "liyuanci:wechat-media:" + hex.EncodeToString(namespace[:]) + ":"
}

// 只有赢得预约写入的体验任务才登记回调归属。归属随预约到期，独立于临时取图索引。
var saveMediaRelayJob = redis.NewScript(`
if redis.call("EXISTS", KEYS[1]) ~= 0 then return 0 end
redis.call("MSET", KEYS[1], ARGV[1], KEYS[2], "1")
redis.call("PEXPIRE", KEYS[1], ARGV[2])
redis.call("PEXPIRE", KEYS[2], ARGV[2])
return 1
`)

var saveContentMediaJob = redis.NewScript(`
if redis.call("EXISTS", KEYS[1]) ~= 0 then return 0 end
redis.call("PSETEX", KEYS[1], ARGV[2], ARGV[1])
redis.call("PSETEX", KEYS[2], ARGV[3], ARGV[4])
if ARGV[5] == "1" then redis.call("PSETEX", KEYS[3], ARGV[2], "1") end
return 1
`)

func (m *wechatMedia) storeJob(ctx context.Context, key string, data []byte, trace string, target *mediaReviewTarget) (bool, error) {
	if target != nil {
		if target.kind == "guide" && m.guideBind != nil && m.guideResult != nil {
			if err := m.guideBind(ctx, target.Owner, target.Image, target.Attempt, trace); err != nil {
				return false, err
			}
			if decision, err := m.store.Get(ctx, m.prefix+"result:"+trace).Result(); err == nil {
				if _, err := m.guideResult(ctx, trace, decision); err != nil {
					return false, err
				}
			}
		}
		raw, err := json.Marshal(target)
		if err != nil {
			return false, err
		}
		relay := "0"
		if m.relayOwnership {
			relay = "1"
		}
		accepted, err := saveContentMediaJob.Run(ctx, m.store, []string{key, m.prefix + target.kind + ":" + trace, m.prefix + "owner:" + trace}, data, mediaReviewTTL.Milliseconds(), mediaResultTTL.Milliseconds(), raw, relay).Int()
		return accepted == 1, err
	}
	if !m.relayOwnership {
		return m.store.SetNX(ctx, key, data, mediaReviewTTL).Result()
	}
	accepted, err := saveMediaRelayJob.Run(ctx, m.store, []string{key, m.prefix + "owner:" + trace}, data, mediaReviewTTL.Milliseconds()).Int()
	return accepted == 1, err
}
