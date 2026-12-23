package contentquery

import (
	"context"
	"sync/atomic"
)

type cacheTraceKey struct{}

// CacheTrace 仅保留有限的结果枚举，不保留缓存键、会话或搜索条件。
type CacheTrace struct{ result, group atomic.Value }

// Group 只记录已知的首页能力组。
func (t *CacheTrace) Group() string {
	value, _ := t.group.Load().(string)
	return value
}

// TraceCache 在请求完成事件上附带候选缓存结果。
func TraceCache(ctx context.Context) (context.Context, *CacheTrace) {
	trace := &CacheTrace{}
	return context.WithValue(ctx, cacheTraceKey{}, trace), trace
}

// Outcome 区分不涉及缓存与主动绕过。
func (t *CacheTrace) Outcome() string {
	value, _ := t.result.Load().(string)
	return value
}

func trace(ctx context.Context, result string) {
	if t, ok := ctx.Value(cacheTraceKey{}).(*CacheTrace); ok {
		if t.Outcome() != "error" {
			t.result.Store(result)
		}
	}
}

// CacheFailure 标记缓存适配器异常，仍由业务决定回源。
func CacheFailure(ctx context.Context) { trace(ctx, "error") }
