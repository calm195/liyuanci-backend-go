package privacy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

const reservedManifest = "----------------------------------------------------------------"

// 每个定位项仅存在于加密恢复文件中。账号、业务正文及访问凭据不进入清单。
type objectSpec struct {
	Domain  string
	Key     string
	Version string
	AssetID string
	After   time.Time
}

type objectManifest map[string]objectSpec

// 存量 Journal 实现仍能处理历史任务。只有具备独立清单的实现才能推进新版注销。
type manifestJournal interface {
	readManifest(context.Context, string, []byte) (objectManifest, error)
	manifest(context.Context, Intent, objectManifest) (objectManifest, []byte, error)
}

func manifestBinding(id string) securedata.Binding {
	return securedata.Binding{Purpose: "account_object_manifest", ObjectID: id, Version: 1}
}

// manifest 在原账本锁内合并恢复时重现的对象。缺少初始清单时不得从旧库推断清单为空。
func (j *FileJournal) manifest(ctx context.Context, in Intent, add objectManifest) (out objectManifest, hash []byte, err error) {
	if !validID(in.ID) || !in.OnlineCleanup || in.Scope != "account" {
		return nil, nil, command.ErrInvalid
	}
	err = j.access(ctx, add != nil, func(rows map[string]journalRecord) error {
		row, ok := rows[in.ID]
		if !ok || row.Manifest == "" {
			return command.ErrUnavailable
		}
		intent, e := j.decode(ctx, row)
		if e != nil || !intent.OnlineCleanup || intent.Scope != in.Scope || intent.Target != in.Target {
			return command.ErrUnavailable
		}
		out, hash, e = j.mergeManifest(ctx, rows, in, add)
		return e
	})
	if err != nil {
		return nil, nil, err
	}
	return out, hash, nil
}

// mergeManifest 仅在意图账本锁内调用，只有新建记录时允许从空清单开始。
// 不覆盖旧摘要所指向的文件，确保两次落盘之间中断仍可按原指纹恢复。
func (j *FileJournal) mergeManifest(ctx context.Context, rows map[string]journalRecord, in Intent, add objectManifest) (objectManifest, []byte, error) {
	row := rows[in.ID]
	out := make(objectManifest)
	var hash []byte
	var err error
	if row.Manifest != "" {
		hash, err = hex.DecodeString(row.Manifest)
		if err != nil || len(hash) != sha256.Size {
			return nil, nil, command.ErrUnavailable
		}
		out, err = j.readManifest(ctx, in.ID, hash)
		if err != nil {
			return nil, nil, err
		}
	}
	if add == nil {
		return out, hash, nil
	}
	for token, item := range add {
		prior, found := out[token]
		if !found || prior.After.Before(item.After) {
			out[token] = item
		}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, nil, err
	}
	defer clear(raw)
	sum := sha256.Sum256(raw)
	if bytes.Equal(hash, sum[:]) {
		return out, hash, nil
	}
	hash = sum[:]
	row.Manifest = hex.EncodeToString(hash)
	envelope, err := j.codec.Encrypt(ctx, manifestBinding(in.ID), raw)
	if err != nil {
		return nil, nil, err
	}
	file := j.objectFile(in.ID, row.Manifest)
	if err = file.access(ctx, true, func(entries map[string]journalRecord) error {
		entries[in.ID] = journalRecord{ID: in.ID, Envelope: envelope}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	rows[in.ID] = row
	return out, hash, nil
}

func (j *FileJournal) objectFile(id, digest string) *FileJournal {
	return &FileJournal{path: j.path + "." + id + "." + digest + ".objects", codec: j.codec, log: j.log}
}

// readManifest 按已核验的账本指纹读取一份清单。路径只使用规范 UUID 与十六进制摘要。
func (j *FileJournal) readManifest(ctx context.Context, id string, hash []byte) (out objectManifest, err error) {
	if !validID(id) || len(hash) != sha256.Size {
		return nil, command.ErrUnavailable
	}
	file := j.objectFile(id, hex.EncodeToString(hash))
	err = file.access(ctx, false, func(entries map[string]journalRecord) error {
		record, found := entries[id]
		if !found || record.ID != id || len(entries) != 1 {
			return command.ErrUnavailable
		}
		raw, failure := j.codec.Decrypt(ctx, manifestBinding(id), record.Envelope)
		if failure != nil {
			return failure
		}
		defer clear(raw)
		sum := sha256.Sum256(raw)
		if !bytes.Equal(hash, sum[:]) || json.Unmarshal(raw, &out) != nil || out == nil {
			return command.ErrUnavailable
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CheckObjectRecovery 用 AllIntents 中的已确认指纹核对数据库和清单，不为每个任务重读整本账。
func CheckObjectRecovery(ctx context.Context, j Journal, intent Intent, expected []byte) error {
	store, ok := j.(manifestJournal)
	if !ok || !intent.OnlineCleanup || intent.Scope != "account" || len(expected) != sha256.Size || intent.confirmedManifest != hex.EncodeToString(expected) {
		return command.ErrUnavailable
	}
	if _, err := store.readManifest(ctx, intent.ID, expected); err != nil {
		return command.ErrUnavailable
	}
	return nil
}
