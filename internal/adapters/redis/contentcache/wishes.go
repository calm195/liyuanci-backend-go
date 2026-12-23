package contentcache

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
)

type wishState struct {
	prefix       string
	log          *zap.Logger
	mu           sync.Mutex
	filling      map[string]chan struct{}
	until        atomic.Int64
	resetPending atomic.Bool
	recovering   atomic.Bool
	completed    map[string]uint64
}

const wishBudget = 10 * time.Millisecond

// NewPublic 新版候选与旧版物理隔离，关闭时保持原行为。
func NewPublic(client redis.UniversalClient, ttl time.Duration, env string, enabled bool, log *zap.Logger) *Cache {
	c := New(client, ttl)
	if enabled && client != nil {
		if log == nil {
			log = zap.NewNop()
		}
		c.wishes = &wishState{prefix: "content-candidates:v2:{" + env + ":wishes}:", log: log, filling: make(map[string]chan struct{}), completed: make(map[string]uint64)}
	}
	return c
}

// WishCaching 只影响心愿无过滤时间序首页。
func (c *Cache) WishCaching() bool { return c.wishes != nil }

// 全部版本键共享代次。代次被逐出时先删除残留数据，拒绝旧请求覆盖新代次。
const wishRead = `local v=redis.call('get',KEYS[1])
if not v then
 redis.call('del',KEYS[2],KEYS[3],KEYS[4])
 v=ARGV[1]
 redis.call('set',KEYS[1],v)
end
if redis.call('strlen',KEYS[5])>32768 then
 redis.call('del',KEYS[5])
 return {v,'','oversize'}
end
return {v,redis.call('get',KEYS[5]) or '',''}`
const wishWrite = `if redis.call('get',KEYS[1])~=ARGV[1] then return 0 end
if (redis.call('get',KEYS[2]) or '')~=ARGV[4] then return 0 end
redis.call('psetex',KEYS[2],ARGV[2],ARGV[3])
return 1`
const wishReset = `redis.call('set',KEYS[1],ARGV[1])
return redis.call('del',KEYS[2],KEYS[3],KEYS[4])`

func (s *wishState) keys() []string {
	p := s.prefix
	return []string{p + "generation", p + "time-legacy", p + "time-box", p + "time-box-v2"}
}

func (c *Cache) invalidateWishes(ctx context.Context) {
	bounded, cancel := context.WithTimeout(ctx, wishBudget)
	defer cancel()
	s := c.wishes
	if c.client.Eval(bounded, wishReset, s.keys(), uuid.NewString()).Err() != nil {
		s.until.Store(time.Now().Add(time.Second).UnixNano())
		s.resetPending.Store(true)
		s.log.Warn("心愿候选失效失败", zap.String("event", "wish_cache_reset_failed"))
	}
}

type wishRequest struct {
	rows       []contentquery.Candidate
	hit, dirty bool
}

func (r *wishRequest) Get(context.Context, string) ([]contentquery.Candidate, bool) {
	return r.rows, r.hit
}
func (r *wishRequest) Set(_ context.Context, _ string, rows []contentquery.Candidate) {
	// Set 收到的是未投影的数据库候选。仅读者屏蔽导致的回源不得续期或替换共享数据。
	if r.hit && slices.EqualFunc(rows, r.rows, func(a, b contentquery.Candidate) bool {
		return a.ID == b.ID && a.At.Equal(b.At) && a.Score == b.Score
	}) {
		return
	}
	if validTimeRows(rows) {
		r.rows = append([]contentquery.Candidate{}, rows...)
		r.dirty = true
	}
}

func validTimeRows(rows []contentquery.Candidate) bool {
	if len(rows) > 100 {
		return false
	}
	seen := make(map[string]bool, len(rows))
	for i, row := range rows {
		id, e := uuid.Parse(row.ID)
		if e != nil || id.String() != row.ID || seen[row.ID] || row.At.IsZero() || row.Score != 0 {
			return false
		}
		if i > 0 {
			prev := rows[i-1]
			if row.At.After(prev.At) || row.At.Equal(prev.At) && row.ID >= prev.ID {
				return false
			}
		}
		seen[row.ID] = true
	}
	return true
}

func (s *wishState) generation(group string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.completed[group]
}

func (s *wishState) claim(group string) (chan struct{}, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if active := s.filling[group]; active != nil {
		return active, false
	}
	ch := make(chan struct{})
	s.filling[group] = ch
	return ch, true
}

func (s *wishState) release(group string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completed[group]++
	close(s.filling[group])
	delete(s.filling, group)
}

// BeginWish 在获取业务连接之前完成缓存读取和有界等待。只共享提交成功的候选，
// 每个调用方随后自行执行身份、版本、屏蔽、隐私及内容投影。
func (c *Cache) BeginWish(ctx context.Context, group string, refresh bool) (contentquery.CandidateCache, func(bool)) {
	noop := func(bool) {}
	s := c.wishes
	if s == nil || (group != "time-legacy" && group != "time-box" && group != "time-box-v2") {
		return nil, noop
	}
	if time.Now().UnixNano() < s.until.Load() {
		contentquery.CacheFailure(ctx)
		return nil, noop
	}
	// 通知失败后第一次恢复读取先换代，防止本进程继续复用超时前的空结果。
	if s.recovering.Load() {
		return nil, noop
	}
	if s.resetPending.Load() {
		if !s.recovering.CompareAndSwap(false, true) {
			return nil, noop
		}
		if s.resetPending.Swap(false) {
			c.invalidateWishes(ctx)
		}
		s.recovering.Store(false)
		if s.resetPending.Load() {
			contentquery.CacheFailure(ctx)
			return nil, noop
		}
	}
	key := s.prefix + group
	for attempt := 0; attempt < 2; attempt++ {
		generation := s.generation(group)
		bounded, cancel := context.WithTimeout(ctx, wishBudget)
		pair, e := c.client.Eval(bounded, wishRead, append(s.keys(), key), uuid.NewString()).StringSlice()
		cancel()
		if e != nil || len(pair) != 3 {
			if ctx.Err() == nil {
				s.until.Store(time.Now().Add(time.Second).UnixNano())
			}
			contentquery.CacheFailure(ctx)
			return nil, noop
		}
		if pair[2] != "" {
			contentquery.CacheFailure(ctx)
		}
		r := &wishRequest{}
		// 同一代次内也可能有其他实例先完成预热，提交后用旧值和代次双重比较。
		commit := func(ok bool) {
			if ok && r.dirty {
				c.storeWish(ctx, key, pair[0], pair[1], r.rows)
			}
		}
		if !refresh && pair[1] != "" {
			if len(pair[1]) <= 32<<10 && json.Unmarshal([]byte(pair[1]), &r.rows) == nil && r.rows != nil && validTimeRows(r.rows) {
				r.hit = true
				return r, commit
			}
			contentquery.CacheFailure(ctx)
		}
		ch, leader := s.claim(group)
		if leader {
			if attempt == 0 && !refresh && s.generation(group) != generation {
				s.release(group)
				continue
			}
			return r, func(ok bool) {
				defer s.release(group)
				commit(ok)
			}
		}
		if refresh {
			return nil, noop
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, noop
		case <-time.After(wishBudget):
			return nil, noop
		}
	}
	return nil, noop
}

func (c *Cache) storeWish(ctx context.Context, key, version, prior string, rows []contentquery.Candidate) {
	data, e := json.Marshal(rows)
	if e != nil || len(data) > 32<<10 {
		return
	}
	bounded, cancel := context.WithTimeout(ctx, wishBudget)
	defer cancel()
	s := c.wishes
	n, e := c.client.Eval(bounded, wishWrite, []string{s.prefix + "generation", key}, version, c.ttl.Milliseconds(), data, prior).Int()
	if e != nil {
		contentquery.CacheFailure(ctx)
		if ctx.Err() == nil {
			s.until.Store(time.Now().Add(time.Second).UnixNano())
		}
	} else if n == 0 {
		s.log.Info("心愿候选或代次变化，已舍弃旧写入", zap.String("event", "wish_cache_conflict"))
	}
}
