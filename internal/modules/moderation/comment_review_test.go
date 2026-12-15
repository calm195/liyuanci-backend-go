package moderation

import (
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"testing"
)

func TestCheckNickname(t *testing.T) {
	task := entity.ModerationTask{ID: "test", ContentVersion: 2}
	for _, tc := range []struct{ raw, processed, expected, result string }{
		{"", "", "", "absent"},
		{"木棉", "木棉", "木棉", "unchanged"},
		{"小棉123456789", "小棉123456789", "小棉[已脱敏]", "masked"},
		{"木棉", "同学", "同学", "masked"},
		{"木棉", "", "", ""},
		{"", "伪造", "", ""},
	} {
		proof, output, err := checkNickname(task, tc.raw, tc.processed)
		if tc.result == "" {
			if err == nil || proof != nil || output != "" {
				t.Fatal("不合规候选获得了凭据")
			}
			continue
		}
		if err != nil || proof.Result != tc.result || output != tc.expected || !proof.valid(task, output) {
			t.Fatal("昵称处理结论错误", tc.result, err)
		}
		next := task
		next.ContentVersion++
		if proof.valid(next, output) || proof.valid(task, output+"x") {
			t.Fatal("处理凭据被跨版复用")
		}
	}
}
