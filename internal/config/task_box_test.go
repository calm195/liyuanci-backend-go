package config

import "testing"

// TestTaskBoxPauses 验证新增开关不影响旧配置，环境层能独立暂停和恢复各路径。
func TestTaskBoxPauses(t *testing.T) {
	const base = "mode: foundation\n"
	old, err := Load(fixture(t, base, "environment: development\n"))
	if err != nil || old.Business.TaskBox != (TaskBoxPauses{}) {
		t.Fatal("旧配置不应暂停任务盒", err)
	}
	const paused = "business:\n  taskbox:\n    pausereads: true\n    pausewrites: true\n    pausetasks: true\n    pausefeedback: true\n    pausenotices: true\n    pauseowners: true\n    pauseprivatereads: true\n    pauseprivatewrites: true\n    pausepreviews: true\n"
	all, err := Load(fixture(t, base, paused))
	if err != nil || all.Business.TaskBox != (TaskBoxPauses{PauseReads: true, PauseWrites: true, PauseTasks: true, PauseFeedback: true, PauseNotices: true, PauseOwners: true, PausePrivateReads: true, PausePrivateWrites: true, PausePreviews: true}) {
		t.Fatal("暂停开关未加载", err)
	}
	partial, err := Load(fixture(t, base+paused, "business:\n  taskbox:\n    pausereads: false\n    pausewrites: false\n    pausetasks: false\n"))
	if err != nil || partial.Business.TaskBox != (TaskBoxPauses{PauseFeedback: true, PauseNotices: true, PauseOwners: true, PausePrivateReads: true, PausePrivateWrites: true, PausePreviews: true}) {
		t.Fatal("恢复覆盖影响了其他暂停项", err)
	}
	for _, field := range []string{"pausereads: broken", "pausenotice: true"} {
		if _, err = Load(fixture(t, base, "business:\n  taskbox:\n    "+field+"\n")); err == nil {
			t.Fatal("错误配置未被拒绝", field)
		}
	}
}
