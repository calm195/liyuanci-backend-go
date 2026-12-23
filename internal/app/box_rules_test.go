package app

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
)

// TestPostgresBoxRules 交错使用两种实现，冷启动、全局故障与重新发布分开核验。
func TestPostgresBoxRules(t *testing.T) {
	f := testBox(t)
	ctx := t.Context()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	_, ids := prepareQueuedBox(t, &f, 1142, time.Hour)
	_, codec, _ := perfService(t, f)
	base := moderation.TaskBoxScreening{DB: f.db, Codec: codec}
	core, events := observer.New(zap.InfoLevel)
	cached := base.WithRuleCache(zap.New(core))
	must(moderation.InitializeBuiltin(ctx, f.db))
	run := func(w moderation.TaskBoxScreening) time.Duration {
		start := time.Now()
		r, e := w.ProcessNext(ctx)
		must(e)
		if !r.Applied {
			t.Fatal("未完成筛查", r)
		}
		return time.Since(start)
	}
	run(cached)
	// 从领取语句返回到事务完成，双方使用相同探针，排除领取前的等待。
	var locked time.Time
	const probe = "test:box_rules_lock"
	must(f.db.Callback().Row().After("gorm:row").Register(probe, func(q *gorm.DB) {
		if strings.Contains(q.Statement.SQL.String(), "FOR UPDATE OF b SKIP LOCKED") {
			locked = time.Now()
		}
	}))
	defer f.db.Callback().Row().Remove(probe)
	var cold, hot, coldLock, hotLock []time.Duration
	for range 20 {
		cold = append(cold, run(base))
		if locked.IsZero() {
			t.Fatal("未记录领取时点")
		}
		coldLock = append(coldLock, time.Since(locked))
		locked = time.Time{}
		hot = append(hot, run(cached))
		if locked.IsZero() {
			t.Fatal("未记录复用领取时点")
		}
		hotLock = append(hotLock, time.Since(locked))
		locked = time.Time{}
	}
	for range 1000 {
		run(cached)
	}
	slices.Sort(cold)
	slices.Sort(hot)
	slices.Sort(coldLock)
	slices.Sort(hotLock)
	t.Logf("任务盒领取后至提交 P95 冷编译 %s，复用 %s", coldLock[18], hotLock[18])
	t.Logf("任务盒全路径单条 P95 冷编译 %s，复用 %s", cold[18], hot[18])
	if events.Len() != 1 {
		t.Fatal("稳定版重复装载", events.Len())
	}
	var head entity.WordlistHead
	must(f.db.Take(&head, "kind=?", "ordinary_violation").Error)
	must(f.db.Model(&entity.WordlistHead{}).Where("kind=?", head.Kind).Update("effective_id", nil).Error)
	if _, err := cached.ProcessNext(ctx); err == nil {
		t.Fatal("缺版未阻断")
	}
	must(f.db.Model(&entity.WordlistHead{}).Where("kind=?", head.Kind).Update("effective_id", head.EffectiveID).Error)
	previous := *head.EffectiveID
	wl, e := f.moderation.CreateWordlist(ctx, f.super, uuid.NewString(), "", moderation.WordlistInput{Kind: "ordinary_violation", Entries: []string{"操场"}, ExpectedVersion: head.Version})
	must(e)
	must(f.db.Take(&head, "kind=?", head.Kind).Error)
	_, e = f.moderation.PublishWordlist(ctx, f.super, uuid.NewString(), "", wl.ID, moderation.WordlistPublish{ExpectedVersion: wl.Version, ExpectedHeadVersion: head.Version})
	must(e)
	run(cached)
	var n int64
	must(f.db.Model(&entity.TaskBoxEntry{}).Where("id IN ? AND status='approved'", ids).Count(&n).Error)
	if n != 1041 || events.Len() != 2 {
		t.Fatal("词库切换未生效", n, events.Len())
	}
	var row entity.TaskBoxEntry
	must(f.db.Take(&row, "id IN ? AND status='pending' AND screening='clear'", ids).Error)
	if row.ScreenAttempts != 0 {
		t.Fatal("共享失败扣减单条额度")
	}
	// 通过正式恢复与发布命令交替切换规则，两个独立实例均须按新版本决定。
	scanners := []moderation.TaskBoxScreening{cached, base.WithRuleCache(zap.New(core))}
	for i := range 100 {
		must(f.db.Take(&head, "kind=?", head.Kind).Error)
		restored, e := f.moderation.RestoreWordlist(ctx, f.super, uuid.NewString(), "", previous, moderation.WordlistRestore{ExpectedHeadVersion: head.Version})
		must(e)
		previous = *head.EffectiveID
		must(f.db.Take(&head, "kind=?", head.Kind).Error)
		_, e = f.moderation.PublishWordlist(ctx, f.super, uuid.NewString(), "", restored.ID, moderation.WordlistPublish{ExpectedVersion: restored.Version, ExpectedHeadVersion: head.Version})
		must(e)
		run(scanners[(i/2)%2])
		if i%2 == 0 {
			n++
		}
		var approved int64
		must(f.db.Model(&entity.TaskBoxEntry{}).Where("id IN ? AND status='approved'", ids).Count(&approved).Error)
		if approved != n {
			t.Fatal("交错切版误判", i, approved, n)
		}
	}
	if events.Len() != 102 {
		t.Fatal("装载次数不符", events.Len())
	}
}
