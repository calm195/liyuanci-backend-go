package moderation

import "testing"

// TestTaskBoxReviewRoute 覆盖正文、署名、旧密文与举报的优先级。
func TestTaskBoxReviewRoute(t *testing.T) {
	pass, review := false, true
	clear := WordlistEvaluation{}
	hint := WordlistEvaluation{Matches: []WordlistMatch{{Disposition: "hint"}}}
	school := WordlistEvaluation{Routes: []string{"school"}}
	ordinary := WordlistEvaluation{Routes: []string{"ordinary_violation"}}
	crisis := WordlistEvaluation{Routes: []string{"crisis"}}
	for _, tc := range []struct {
		name, kind  string
		manual      *bool
		body, label WordlistEvaluation
		want        boxReviewRoute
	}{
		{"无风险任务", "task", &pass, clear, clear, boxAutomatic},
		{"仅提示回复", "reply", &pass, hint, clear, boxAutomatic},
		{"无风险反馈", "feedback", &pass, clear, clear, boxAutomatic},
		{"无风险举报", "report", &pass, clear, clear, boxManual},
		{"旧稿缺失微信结论", "task", nil, clear, clear, boxManual},
		{"微信复核", "feedback", &review, clear, clear, boxManual},
		{"正文涉校", "reply", &pass, school, clear, boxManual},
		{"署名违规", "task", &pass, clear, ordinary, boxManual},
		{"署名危机优先", "task", &review, school, crisis, boxCrisis},
		{"举报危机优先", "report", &pass, crisis, clear, boxCrisis},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := boxRoute(tc.kind, tc.manual, tc.body, tc.label); got != tc.want {
				t.Fatalf("分流结果 %v，期望 %v", got, tc.want)
			}
		})
	}
}
