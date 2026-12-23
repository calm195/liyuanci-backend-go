package moderation

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

var errColdRules = errors.New("任务盒词库需要装载")

type boxRuleCache struct {
	current atomic.Pointer[rules]
	loading chan struct{}
	log     *zap.Logger
}

// WithRuleCache 给常驻筛查器分配独立缓存，值接收者仅复制指针。
func (w TaskBoxScreening) WithRuleCache(log *zap.Logger) TaskBoxScreening {
	if log == nil {
		log = zap.NewNop()
	}
	w.cache = &boxRuleCache{loading: make(chan struct{}, 1), log: log}
	return w
}

// 一条语句固定分流时点。热路径只读版本，不能在持有任务锁时等候编译。
func (w TaskBoxScreening) boxRules(db *gorm.DB) (rules, *wordlistMatchers, error) {
	if w.cache == nil {
		r, e := readRules(db)
		if e != nil {
			return rules{}, nil, e
		}
		m, e := compileWordlists(r)
		return r, m, e
	}
	var ids []string
	err := db.Raw(`SELECT v.id FROM public.wordlist_heads h
 JOIN public.wordlist_versions v ON v.id=h.effective_id AND v.type=h.kind AND v.status='published'
 WHERE h.kind IN ('builtin','crisis','school','ordinary_violation')
 ORDER BY CASE h.kind WHEN 'builtin' THEN 1 WHEN 'crisis' THEN 2 WHEN 'school' THEN 3 ELSE 4 END`).Scan(&ids).Error
	if err != nil {
		return rules{}, nil, err
	}
	if len(ids) != 4 {
		return rules{}, nil, command.ErrUnavailable
	}
	r := w.cache.current.Load()
	if r == nil || r.versionIDs() != [4]string(ids) {
		return rules{}, nil, errColdRules
	}
	return *r, r.matcher, nil
}

func (w TaskBoxScreening) loadMatcher(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case w.cache.loading <- struct{}{}:
	}
	defer func() { <-w.cache.loading }()
	var snapshot rules
	started := time.Now()
	err := w.DB.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		_, _, e := w.boxRules(db)
		if !errors.Is(e, errColdRules) {
			return e
		}
		snapshot, e = readRules(db)
		return e
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil || snapshot.builtin.ID == "" {
		return err
	}
	loaded := time.Now()
	matcher, err := compileWordlists(snapshot)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// 仅发布不可变匹配器和证据所需的版本，不保留装载用的完整词条切片。
	w.cache.current.Store(&rules{builtin: snapshot.builtin, crisis: snapshot.crisis, school: snapshot.school, ordinary: snapshot.ordinary, matcher: matcher})
	w.cache.log.Info("任务盒词库装载完成", zap.String("event", "box_rules_loaded"), zap.Duration("load", loaded.Sub(started)), zap.Duration("compile", time.Since(loaded)))
	return nil
}
