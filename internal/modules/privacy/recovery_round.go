package privacy

import (
	"context"

	"github.com/google/uuid"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// 恢复轮次独立于业务快照。只允许沿用本账本仍处于恢复中的随机轮次，
// 任务表也必须同时持有这个值；旧库中任意一次已经结束的轮次均不可复用。
func (j *FileJournal) roundFile() *FileJournal {
	return &FileJournal{path: j.path + ".account-recovery", codec: j.codec, log: j.log}
}

func roundBinding(id string) securedata.Binding {
	return securedata.Binding{Purpose: "account_recovery_round", ObjectID: id, Version: 1}
}

// AccountRecoveryRound 返回活动轮次；仅显式灾备允许创建，启动检查不得自动认领。
func (j *FileJournal) AccountRecoveryRound(ctx context.Context, begin bool) (round string, err error) {
	err = j.roundFile().access(ctx, begin, func(rows map[string]journalRecord) error {
		if len(rows) == 0 {
			if !begin {
				return nil
			}
			round = uuid.NewString()
			envelope, e := j.codec.Encrypt(ctx, roundBinding(round), []byte(round))
			if e != nil {
				return e
			}
			rows[round] = journalRecord{ID: round, Envelope: envelope}
			return nil
		}
		if len(rows) != 1 {
			return command.ErrUnavailable
		}
		for id, row := range rows {
			if !validID(id) || id != row.ID {
				return command.ErrUnavailable
			}
			raw, e := j.codec.Decrypt(ctx, roundBinding(id), row.Envelope)
			defer clear(raw)
			if e != nil || string(raw) != id {
				return command.ErrUnavailable
			}
			round = id
		}
		return nil
	})
	return
}

// FinishAccountRecovery 仅在最终核验通过后关闭轮次，迟到的旧进程不能结束新一轮恢复。
func (j *FileJournal) FinishAccountRecovery(ctx context.Context, round string) error {
	return j.roundFile().access(ctx, true, func(rows map[string]journalRecord) error {
		if !validID(round) || len(rows) != 1 || rows[round].ID != round {
			return command.ErrUnavailable
		}
		delete(rows, round)
		return nil
	})
}
