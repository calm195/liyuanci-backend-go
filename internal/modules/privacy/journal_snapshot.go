package privacy

import (
	"context"
	"os"
	"sort"
	"time"

	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// JournalSnapshot 持有一次核验轮次的密文和排序索引，使用方必须调用 Finish。
type JournalSnapshot struct {
	journal    *FileJournal
	file       *os.File
	info       os.FileInfo
	ids        []string
	rows       map[string]journalRecord
	pages      int
	decodeTime time.Duration
}

// SnapshotsEnabled 只影响完整核验，不改变在线写入和恢复重放。
func (j *FileJournal) SnapshotsEnabled() bool { return j.snapshots }

// Snapshot 在原账本锁内固定只读文件代次。持有文件描述符防止原子替换后复用 inode。
func (j *FileJournal) Snapshot(ctx context.Context) (*JournalSnapshot, error) {
	start := time.Now()
	s := &JournalSnapshot{journal: j}
	e := j.access(ctx, false, func(rows map[string]journalRecord) error {
		s.rows = rows
		file, e := os.Open(j.path)
		if os.IsNotExist(e) && len(rows) == 0 {
			return nil
		}
		if e != nil {
			return e
		}
		s.file = file
		s.info, e = file.Stat()
		if e != nil {
			file.Close()
		}
		return e
	})
	if e != nil {
		return nil, e
	}
	s.ids = make([]string, 0, len(s.rows))
	for id, row := range s.rows {
		if id == "" || id != row.ID {
			if s.file != nil {
				s.file.Close()
			}
			return nil, command.ErrUnavailable
		}
		s.ids = append(s.ids, id)
	}
	sort.Strings(s.ids)
	j.log.Info("删除账本快照已固定", zap.String("event", "journal_snapshot"), zap.Int("records", len(s.ids)), zap.Duration("duration", time.Since(start)))
	return s, nil
}

// AllIntents 在文件锁外按需解密一页，包含已确认行及其不可变清单引用。
func (s *JournalSnapshot) AllIntents(ctx context.Context, after string, limit int) ([]Intent, error) {
	if limit < 1 || limit > 1000 || s.rows == nil {
		return nil, command.ErrInvalid
	}
	start := time.Now()
	s.pages++
	defer func() { s.decodeTime += time.Since(start) }()
	i := sort.Search(len(s.ids), func(i int) bool { return s.ids[i] > after })
	out := make([]Intent, 0, limit)
	for _, id := range s.ids[i:min(len(s.ids), i+limit)] {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		row := s.rows[id]
		in, e := s.journal.decode(ctx, row)
		if e != nil {
			return nil, e
		}
		if in.OnlineCleanup && row.Confirmed {
			in.confirmedManifest = row.Manifest
		}
		out = append(out, in)
	}
	return out, nil
}

// Finish 在原进程间锁下检查文件是否被替换。对象清单的摘要仍逐项由恢复门禁核验。
func (s *JournalSnapshot) Finish(ctx context.Context) (bool, error) {
	if s.rows == nil {
		return false, command.ErrInvalid
	}
	s.rows = nil
	s.ids = nil
	if s.file != nil {
		defer s.file.Close()
	}
	current := false
	e := s.journal.locked(ctx, func() error {
		info, err := os.Stat(s.journal.path)
		if os.IsNotExist(err) {
			current = s.info == nil
			return nil
		}
		if err != nil {
			return command.ErrUnavailable
		}
		current = s.info != nil && os.SameFile(info, s.info) && s.info.Size() == info.Size() && s.info.ModTime().Equal(info.ModTime())
		return nil
	})
	s.journal.log.Info("删除账本快照核验结束", zap.String("event", "journal_finish"), zap.Bool("current", current), zap.Int("pages", s.pages), zap.Duration("decode", s.decodeTime))
	return current, e
}
