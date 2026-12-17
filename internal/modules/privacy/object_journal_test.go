package privacy

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// TestOnlineIntentStartsSealed 覆盖旧库无账号、受理事务回滚重试和空清单边界。
func TestOnlineIntentStartsSealed(t *testing.T) {
	ctx, log := context.Background(), zap.NewNop()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	dir := t.TempDir()
	must(os.Chmod(dir, 0700))
	codec, e := securedata.New(local.Keys{Key: bytes.Repeat([]byte{3}, 32), Logger: log}, log)
	must(e)
	open := func() *FileJournal {
		j, e := NewFileJournal(filepath.Join(dir, "deletions.json"), codec, log)
		must(e)
		return j
	}
	j := open()
	in := Intent{Scope: "account", ID: uuid.NewString(), Target: uuid.NewString(), OnlineCleanup: true}
	if j.Append(ctx, in) == nil {
		t.Fatal("允许未采集的注销意图落盘")
	}
	staged := objectSpec{Domain: "staging", Key: "media-staging/fixture", After: time.Unix(10, 0).UTC()}
	initial := objectManifest{"staged": staged}
	in.initial = &initial
	must(j.Append(ctx, in))
	// 独立账本已发布，但数据库快照早于注册时间：完全没有业务行可以补采。
	recovered := open()
	pending, e := recovered.Pending(ctx, "", 10)
	must(e)
	if len(pending) != 1 || pending[0].initial != nil {
		t.Fatal("读取恢复意图有误")
	}
	inventory, hash, e := recovered.manifest(ctx, pending[0], objectManifest{})
	must(e)
	if len(inventory) != 1 || inventory["staged"] != staged {
		t.Fatal("空快照抹掉了已受理的对象")
	}
	// 同一意图重试时只合并，不覆盖已有对象或缩短已签发的写入窗口。
	staged.After = staged.After.Add(-time.Second)
	more := objectManifest{"staged": staged, "avatar": {Domain: "avatar", Key: "avatars/fixture.png"}}
	in.initial = &more
	must(recovered.Append(ctx, in))
	inventory, nextHash, e := recovered.manifest(ctx, pending[0], nil)
	must(e)
	if bytes.Equal(hash, nextHash) || len(inventory) != 2 || inventory["staged"] != initial["staged"] {
		t.Fatal("重试丢失清单或缩短写入窗口")
	}
	// 意图存在，清单副本不可读时不得用空快照重新封存。
	files, e := filepath.Glob(filepath.Join(dir, "*.objects"))
	must(e)
	for _, file := range files {
		must(os.Rename(file, file+".away"))
	}
	if _, _, e = recovered.manifest(ctx, pending[0], objectManifest{}); e == nil {
		t.Fatal("缺失清单仍继续")
	}
	if e = recovered.Append(ctx, in); e == nil {
		t.Fatal("重复受理掩盖了清单丢失")
	}
}
