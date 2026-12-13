package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/gateway"
	"github.com/calm195/liyuanci-backend-go/internal/config"
)

const (
	mediaRelayLimit           = 256
	mediaRelayBody            = 64 << 10
	mediaGuideOwnershipHeader = "X-Liyuanci-Media-Ownership"
)

type mediaRelayPacket struct {
	Query    string
	Body     []byte
	Received time.Time
	Expires  time.Time
}

type mediaRelayAttempt struct {
	next  time.Time
	delay time.Duration
}

type mediaRelay struct {
	push                  *gateway.MediaPush
	store                 *redis.Client
	log                   *zap.Logger
	client                *http.Client
	target, prefix, spool string
	mu                    sync.Mutex
	attempts              map[string]mediaRelayAttempt
}

func runMediaRelay(ctx context.Context, cfg config.Config, log *zap.Logger) error {
	media := cfg.Business.WeChatMedia
	api, addrErr := netip.ParseAddrPort(cfg.Server.Address)
	cache, redisErr := netip.ParseAddrPort(cfg.Redis.Address)
	if media.Validate() != nil || media.RelayAddress == "" || addrErr != nil || !api.Addr().IsLoopback() ||
		api.Port() == 0 || cfg.Server.Address == media.RelayAddress || !cfg.Redis.Enabled ||
		redisErr != nil || !cache.Addr().IsLoopback() || cfg.Redis.Password == "" {
		return errors.New("体验媒体转发需要独立鉴权 Redis、回环 API 和转发配置")
	}
	push, err := gateway.NewMediaPush(media.Token, cfg.Business.WeChatAppID, media.EncodingAESKey)
	if err != nil {
		return errors.New("媒体转发验签配置无效")
	}
	if err := os.MkdirAll(media.RelaySpool, 0700); err != nil {
		return errors.New("媒体转发队列目录不可用")
	}
	info, err := os.Stat(media.RelaySpool)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return errors.New("媒体转发队列目录权限必须为 0700")
	}
	release, err := lockMediaRelaySpool(media.RelaySpool)
	if err != nil {
		return err
	}
	defer release()
	store := redis.NewClient(&redis.Options{
		Addr: cfg.Redis.Address, Username: cfg.Redis.Username, Password: cfg.Redis.Password, DB: cfg.Redis.DB,
		ContextTimeoutEnabled: true, MaxRetries: -1,
	})
	defer store.Close()
	relay := &mediaRelay{
		push: push, store: store, log: log, target: "http://" + cfg.Server.Address + mediaCallbackPath,
		client: &http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		prefix: mediaPrefix(cfg.Business.WeChatAppID, media.Token), spool: media.RelaySpool,
		attempts: make(map[string]mediaRelayAttempt),
	}
	loopCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
				relay.deliver(loopCtx)
			}
		}
	}()
	defer func() { stop(); <-done }()
	server := &http.Server{
		Addr: media.RelayAddress, Handler: relay, ReadHeaderTimeout: time.Second,
		ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, MaxHeaderBytes: 8 << 10,
	}
	return serveHTTP(ctx, server, 3*time.Second, log)
}

func (r *mediaRelay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost || req.URL.Path != mediaCallbackPath {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, req.Body, mediaRelayBody))
	defer clear(raw)
	if err != nil || len(req.URL.RawQuery) > 2048 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	trace, _, err := r.push.Result(req.URL.Query(), raw)
	if err != nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if trace == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	now := time.Now()
	stamp, _ := strconv.ParseInt(req.URL.Query().Get("timestamp"), 10, 64)
	expires := time.Unix(stamp, 0).Add(9 * time.Minute)
	if latest := now.Add(8 * time.Minute); latest.Before(expires) {
		expires = latest
	}
	if !expires.After(now) {
		w.WriteHeader(http.StatusGone)
		return
	}
	packet := mediaRelayPacket{Query: req.URL.RawQuery, Body: raw, Received: now, Expires: expires}
	// 同一个签名包占一个位置。单进程串行投递，终态由接收端原子去重。
	key := sha256.Sum256(append([]byte(packet.Query+"\x00"), raw...))
	if err := r.enqueue(hex.EncodeToString(key[:]), packet); err != nil {
		r.log.Warn("体验审核回调入队失败")
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (r *mediaRelay) enqueue(key string, packet mediaRelayPacket) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	path := filepath.Join(r.spool, key+".json")
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	entries, err := os.ReadDir(r.spool)
	if err != nil || len(entries) > mediaRelayLimit {
		return errors.New("体验审核回调队列已满或不可读")
	}
	temp, err := os.CreateTemp(r.spool, ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	err = json.NewEncoder(temp).Encode(packet)
	if err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(r.spool)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (r *mediaRelay) deliver(ctx context.Context) {
	entries, err := os.ReadDir(r.spool)
	if err != nil {
		r.log.Warn("体验审核回调队列读取失败")
		return
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		if filepath.Ext(entry.Name()) != ".json" || r.attempts[entry.Name()].next.After(time.Now()) {
			continue
		}
		path := filepath.Join(r.spool, entry.Name())
		if r.deliverPacket(ctx, path) {
			if err := os.Remove(path); err != nil {
				r.log.Warn("体验审核回调队列清理失败")
			}
			delete(r.attempts, entry.Name())
			continue
		}
		delay := r.attempts[entry.Name()].delay * 2
		if delay == 0 {
			delay = time.Second
		}
		delay = min(delay, 30*time.Second)
		r.attempts[entry.Name()] = mediaRelayAttempt{next: time.Now().Add(delay), delay: delay}
	}
}

func (r *mediaRelay) deliverPacket(ctx context.Context, path string) bool {
	raw, err := os.ReadFile(path)
	var packet mediaRelayPacket
	if err != nil {
		return false
	}
	if json.Unmarshal(raw, &packet) != nil || !packet.Expires.After(time.Now()) {
		r.log.Warn("体验审核回调已过期或无法解析")
		return true
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.target+"?"+packet.Query, bytes.NewReader(packet.Body))
	if err != nil {
		return true
	}
	trace, _, err := r.push.Result(req.URL.Query(), packet.Body)
	if err != nil || trace == "" {
		return true
	}
	lookup, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	owned, err := r.store.Exists(lookup, r.prefix+"owner:"+trace).Result()
	cancel()
	guideOnly := err != nil || owned == 0
	if guideOnly {
		// 临时索引缺失时，签名包仍可交由同机 API 核对攻略的持久追踪号。
		req.Header.Set(mediaGuideOwnershipHeader, "guide")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if guideOnly && resp.StatusCode == http.StatusNotFound {
		return time.Since(packet.Received) >= 120*time.Second
	}
	if resp.StatusCode == http.StatusOK {
		body, err := io.ReadAll(io.LimitReader(resp.Body, 32))
		if err == nil && string(body) == "success" {
			r.log.Info("体验审核回调转发完成")
			return true
		}
		return false
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
		r.log.Warn("体验审核回调被拒绝", zap.Int("status", resp.StatusCode))
		return true
	}
	return false
}

// 锁覆盖转发进程生命周期，重启时回收中断写入的临时文件。
func lockMediaRelaySpool(directory string) (func(), error) {
	lock, err := os.OpenFile(filepath.Join(directory, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, errors.New("体验审核回调队列锁无法打开")
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, errors.New("体验审核回调队列已被占用")
	}
	release := func() { _ = lock.Close() }
	entries, err := os.ReadDir(directory)
	if err == nil {
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".pending-") {
				if err = os.Remove(filepath.Join(directory, entry.Name())); err != nil {
					break
				}
			}
		}
	}
	if err != nil {
		release()
		return nil, errors.New("体验审核回调队列无法清理中断写入")
	}
	return release, nil
}
