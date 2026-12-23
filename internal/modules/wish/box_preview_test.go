package wish

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// TestTaskBoxCommandCompatibility 验证新增字段在旧命令中不参与摘要，确认规则与正文代次在新命令中参与摘要。
func TestTaskBoxCommandCompatibility(t *testing.T) {
	in := BoxInput{CommentInput: CommentInput{Body: "测试", Kind: "运动", ExpectedPostVersion: 2}, EventVersion: 1}
	raw, err := json.Marshal(in)
	const legacy = `{"body":"测试","kind":"运动","expected_post_version":2,"expected_comments_epoch":0,"name":"","description":"","starts_at":"0001-01-01T00:00:00Z","opens_at":"0001-01-01T00:00:00Z","category":"","tag":"","kinds":null,"enabled":null,"expected_task_box_event_version":1,"image_ids":null,"decision":"","reason":"","key":"","wish_id":""}`
	if err != nil || string(raw) != legacy {
		t.Fatal("原键核实所需字段序列发生变化")
	}
	s := &Service{receiptKey: []byte(strings.Repeat("x", 32))}
	saved := s.commentDigest(in)
	v := 1
	in.SealedPreviewVersion = &v
	if s.commentDigest(in) == saved {
		t.Fatal("预告确认未绑定命令")
	}
	in.SealedPreviewVersion = nil
	in.ExpectedRevision = 1
	if s.commentDigest(in) == saved {
		t.Fatal("正文代次未绑定命令")
	}
}

func TestTaskBoxIdentityScope(t *testing.T) {
	tags := boxLabelScope{"student": {Tags: contentquery.CommentTags{Campus: "wushan"}}}
	row := boxRow{Type: "task", AuthorID: "student"}
	p := boxPayload{Label: "获准称呼"}
	if tags.label(row, p) != "小鲤鱼" {
		t.Fatal("旧卡来源不明仍返回了署名")
	}
	for _, mode := range []string{"semi", "anonymous"} {
		p.IdentityVersion = 1
		p.Identity = &contentquery.IdentityInput{Mode: mode, Tags: &contentquery.CommentTags{Campus: "wushan"}}
		if tags.label(row, p) != p.Label {
			t.Fatal("获准称呼丢失")
		}
		hidden := boxLabelScope{"student": {Tags: tags["student"].Tags, Hidden: true}}
		got := hidden.label(row, p)
		if mode == "semi" && !hidden.valid("student", p.Identity) {
			t.Fatal("主动隐藏不应阻止编辑自己的有效卡")
		}
		if mode == "semi" && got != "小鲤鱼" || mode == "anonymous" && got != p.Label {
			t.Fatal("隐藏规则跨身份档位")
		}
		p.Identity.Tags.Campus = "international"
		if mode == "semi" && tags.label(row, p) != "小鲤鱼" {
			t.Fatal("已失效标签泄露")
		}
	}
}

func TestTaskBoxPreviewPauses(t *testing.T) {
	for _, p := range []command.TaskBoxPauses{{PausePrivateReads: true}, {PausePrivateWrites: true}, {PausePreviews: true}, {PauseOwners: true}} {
		ctx := command.WithTaskBoxPauses(context.Background(), p)
		if command.TaskBoxWritesPaused(ctx, "private_edit") != (p.PausePrivateReads || p.PausePrivateWrites) ||
			command.TaskBoxWritesPaused(ctx, "owner") != p.PauseOwners ||
			command.TaskBoxPrivatePaused(ctx) != p.PausePrivateReads || command.TaskBoxPreviewsPaused(ctx) != p.PausePreviews {
			t.Fatal("独立开关未隔离")
		}
		for _, op := range []string{"withdraw", "resolve", "private_resolve", "report", "decision"} {
			if command.TaskBoxWritesPaused(ctx, op) {
				t.Fatalf("开关意外影响 %s", op)
			}
		}
		out := boxMap{}
		boxProgress{TaskCount: 2, CardKinds: []string{"运动"}}.attach(ctx, out, false)
		if (out["card_kinds"] == nil) != p.PausePreviews || out["task_count"] != 2 || out["completed_count"] != nil {
			t.Fatal("封存摘要开关错误")
		}
	}
}
