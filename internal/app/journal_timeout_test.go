package app

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/privacy"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

func TestJournalSnapshotLockTimeout(t *testing.T) {
	log := zap.NewNop()
	codec, err := securedata.New(unavailable{}, log)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "deletions")
	if err = os.Chmod(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	journal, err := privacy.NewFileJournal(path, codec, log, true)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	err = scanDeletionJournal(ctx, nil, journal, "account", 20*time.Millisecond, nil)
	if err != command.ErrUnavailable || ctx.Err() != nil {
		t.Fatalf("快照等待超过单次预算 %v / %v", err, ctx.Err())
	}
}
