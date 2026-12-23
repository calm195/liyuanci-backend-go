package chat

import (
	"context"
	"testing"
)

// TestTaskBoxNoticesPaused 暂停时不应触碰数据库，待处理任务在恢复后仍可由原扫描发现。
func TestTaskBoxNoticesPaused(t *testing.T) {
	out, err := (TaskBoxNoticeWorker{Paused: true}).ProcessNext(context.Background())
	if err != nil || !out.Deferred || out.Applied {
		t.Fatal("暂停提醒仍执行了投递", err)
	}
}
