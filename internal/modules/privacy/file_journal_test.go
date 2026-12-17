package privacy_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/modules/privacy"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// TestJournalPersistence 验证多实例竞争、重启、已确认重放及篡改失败关闭。
func TestJournalPersistence(t *testing.T) {
	ctx := context.Background()
	log := zap.NewNop()
	codec, e := securedata.New(local.Keys{Key: bytes.Repeat([]byte{7}, 32), Logger: log}, log)
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	if e = os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, "journal.json")
	first, e := privacy.NewFileJournal(path, codec, log)
	if e != nil {
		t.Fatal(e)
	}
	second, e := privacy.NewFileJournal(path, codec, log)
	if e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			j := first
			if i%2 == 1 {
				j = second
			}
			errs <- j.Append(ctx, privacy.Intent{ID: fmt.Sprintf("%03d", i), Scope: "account", Target: "私有测试目标"})
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	rows, e := first.AllIntents(ctx, "", 100)
	if e != nil || len(rows) != 20 {
		t.Fatal("并发意图丢失", len(rows), e)
	}
	if e = second.Confirm(ctx, "000"); e != nil {
		t.Fatal(e)
	}
	restarted, e := privacy.NewFileJournal(path, codec, log)
	if e != nil {
		t.Fatal(e)
	}
	pending, e := restarted.Pending(ctx, "", 100)
	if e != nil || len(pending) != 19 {
		t.Fatal("确认状态未持久化", e)
	}
	rows, e = restarted.AllIntents(ctx, "", 100)
	if e != nil || len(rows) != 20 {
		t.Fatal("确认后丢失恢复意图", e)
	}
	if e = restarted.Append(ctx, privacy.Intent{ID: "000", Scope: "account", Target: "其他目标"}); e == nil {
		t.Fatal("同标识修改了目标")
	}
	raw, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(raw, []byte("私有测试目标")) {
		t.Fatal("日志保存了明文目标")
	}
	if e = os.WriteFile(path, []byte("broken"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = restarted.AllIntents(ctx, "", 100); e == nil {
		t.Fatal("损坏账本被当为空账本")
	}
	if e = restarted.Append(ctx, privacy.Intent{ID: "new", Scope: "account", Target: "new"}); e == nil {
		t.Fatal("损坏账本被覆盖")
	}
}

// TestRecoveryRoundPersistence 验证重启恢复、旧进程越轮写入、损坏轮次拒绝放行。
func TestRecoveryRoundPersistence(t *testing.T) {
	ctx, log := context.Background(), zap.NewNop()
	codec, err := securedata.New(local.Keys{Key: bytes.Repeat([]byte{7}, 32), Logger: log}, log)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "journal.json")
	open := func() *privacy.FileJournal {
		j, e := privacy.NewFileJournal(path, codec, log)
		if e != nil {
			t.Fatal(e)
		}
		return j
	}
	j := open()
	if id, e := j.AccountRecoveryRound(ctx, false); id != "" || e != nil {
		t.Fatal("启动检查意外开启轮次", e)
	}
	first, e := j.AccountRecoveryRound(ctx, true)
	if first == "" || e != nil {
		t.Fatal(e)
	}
	again := open()
	if resumed, e := again.AccountRecoveryRound(ctx, true); e != nil || resumed != first {
		t.Fatal("恢复中断丢失进度", e)
	}
	if e = again.FinishAccountRecovery(ctx, first); e != nil {
		t.Fatal(e)
	}
	second, e := j.AccountRecoveryRound(ctx, true)
	if first == second || second == "" || e != nil {
		t.Fatal("不同恢复请求沿用同轮", e)
	}
	if j.FinishAccountRecovery(ctx, first) == nil {
		t.Fatal("旧进程关闭了新一轮恢复")
	}
	if e = os.WriteFile(path+".account-recovery", []byte("broken"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = j.AccountRecoveryRound(ctx, false); e == nil {
		t.Fatal("损坏轮次仍可开放")
	}
	if _, e = j.AccountRecoveryRound(ctx, true); e == nil {
		t.Fatal("覆盖损坏轮次")
	}
}
