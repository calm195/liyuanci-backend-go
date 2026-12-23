package privacy_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/modules/privacy"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// BenchmarkJournalSnapshot 直接生成同格式密文夹具，排除逐条追加的写放大。两条路径复用同一文件。
func BenchmarkJournalSnapshot(b *testing.B) {
	log := zap.NewNop()
	codec, e := securedata.New(local.Keys{Key: bytes.Repeat([]byte{7}, 32), Logger: log}, log)
	if e != nil {
		b.Fatal(e)
	}
	for _, mib := range []int{8, 16, 32} {
		dir := b.TempDir()
		if e := os.Chmod(dir, 0700); e != nil {
			b.Fatal(e)
		}
		path := filepath.Join(dir, "fixture")
		journal, e := privacy.NewFileJournal(path, codec, log, true)
		if e != nil {
			b.Fatal(e)
		}
		const count = 501
		type record struct {
			ID        string
			Envelope  securedata.Envelope
			Confirmed bool
		}
		records := make(map[string]record, count)
		for i := range count {
			id := fmt.Sprintf("%06d", i)
			raw, e := json.Marshal(privacy.Intent{ID: id, Scope: "account", Target: strings.Repeat("x", ((mib<<20)/count-1024)*3/4)})
			if e != nil {
				b.Fatal(e)
			}
			env, e := codec.Encrypt(b.Context(), securedata.Binding{Purpose: "local_deletion_intent", ObjectID: id, Version: 1}, raw)
			if e != nil {
				b.Fatal(e)
			}
			records[id] = record{id, env, i%2 == 0}
		}
		data, e := json.Marshal(records)
		if e != nil || len(data) > 32<<20 || len(data) < (mib-1)<<20 {
			b.Fatal(len(data), e)
		}
		if e := os.WriteFile(path, data, 0600); e != nil {
			b.Fatal(e)
		}
		for _, snapshot := range []bool{false, true} {
			b.Run(fmt.Sprintf("bytes=%d/snapshot=%t", len(data), snapshot), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					read := journal.AllIntents
					var snap *privacy.JournalSnapshot
					if snapshot {
						current, e := journal.Snapshot(b.Context())
						if e != nil {
							b.Fatal(e)
						}
						snap = current
						read = snap.AllIntents
					}
					seen, after := 0, ""
					for {
						rows, e := read(b.Context(), after, 100)
						if e != nil {
							b.Fatal(e)
						}
						seen += len(rows)
						if len(rows) < 100 {
							break
						}
						after = rows[len(rows)-1].ID
					}
					if seen != count {
						b.Fatal(seen)
					}
					if snapshot {
						ok, e := snap.Finish(b.Context())
						if !ok || e != nil {
							b.Fatal(e)
						}
					}
				}
			})
		}
	}
}
