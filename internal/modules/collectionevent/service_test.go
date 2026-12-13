package collectionevent

import (
	"testing"
	"time"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
)

// TestCollectionWindow 验证服务端的开始与结束边界，以及暂停收件后的已有活动可读性。
func TestCollectionWindow(t *testing.T) {
	opens := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	row := entity.CollectionEvent{Mode: "internal", Published: true, OpensAt: opens, ClosesAt: opens.Add(time.Hour)}
	for _, test := range []struct {
		name      string
		at        time.Time
		phase     string
		canSubmit bool
	}{
		{"开始前一微秒", opens.Add(-time.Microsecond), "upcoming", false},
		{"开始时刻", opens, "open", true},
		{"截止前一微秒", row.ClosesAt.Add(-time.Microsecond), "open", true},
		{"截止时刻", row.ClosesAt, "closed", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := Service{}
			event := service.eventProjection(row, test.at, false)
			if event.Phase != test.phase || event.CanSubmit != test.canSubmit {
				t.Fatalf("阶段及收件状态不符：%+v", event)
			}
		})
	}
	paused := Service{pause: true}
	if event := paused.eventProjection(row, opens, false); !event.Published || event.CanSubmit {
		t.Fatal("暂停收件后活动说明应可读取", event)
	}
}

// TestOfficialArticleTarget 验证正式文章目标及已知临时链接的拒绝。
func TestOfficialArticleTarget(t *testing.T) {
	for _, test := range []struct {
		url  string
		want bool
	}{
		{"https://mp.weixin.qq.com/s/Abc_123", true},
		{"HTTPS://MP.WEIXIN.QQ.COM:443/s/Ab_1-X#wechat_redirect", true},
		{"https://mp.weixin.qq.com/s?__biz=abc&mid=1&idx=1&sn=abc", true},
		{"https://mp.weixin.qq.com/mp/appmsg/show?__biz=abc&mid=1&idx=1&sn=a%3Bb", true},
		{"https://mp.weixin.qq.com/s?__biz=abc&mid=1&idx=1&sn=", false},
		{"https://mp.weixin.qq.com/s?__biz=abc&mid=1&idx=1&sn=a&sn=b", false},
		{"https://mp.weixin.qq.com/s/../s/Abc_123", false},
		{"https://mp.weixin.qq.com/s/%2e/Abc_123", false},
		{"https://mp.weixin.qq.com/s/Abc_123?track=x;y", false},
		{"https://mp.weixin.qq.com/s/Abc_123?track=%eg", false},
		{"https://mp.weixin.qq.com/s/Abc_123#fragment%FF", false},
		{"https://mp.weixin.qq.com/s/Abc_123?track=\ufeff", false},
		{"https://mp.weixin.qq.com/s/Abc_123?tempkey=testing", false},
		{"https://mp.weixin.qq.com:444/s/Abc_123", false},
		{"https://mp.weixin.qq.com@invalid.example/s/Abc", false},
		{"http://mp.weixin.qq.com/s/Abc", false},
	} {
		if got := articleAllowed(test.url); got != test.want {
			t.Errorf("文章地址判定与预期不符：%q，%t", test.url, got)
		}
	}
}

// TestOfficialArticleNormalizedTarget 对照管理端输入，确保预览与实际保存的文章地址一致。
func TestOfficialArticleNormalizedTarget(t *testing.T) {
	const formal = "https://mp.weixin.qq.com/s/Abc_123?scene=1"
	for _, tc := range []struct{ input, want string }{
		{"\u3000\ufeff" + formal + "\u3000 ", formal},
		{"https://mp.weixin.qq.com/s/Abc\n_123?scene=1", ""},
		{"https://mp.weixin.qq.com/s/Abc\r\n_123?scene=1", ""},
		{"https://mp.weixin.qq.com/s/../s/Abc_123", ""},
		{"https://mp.weixin.qq.com/s/%2E%2E/Abc_123", ""},
		{"https://mp.weixin.qq.com/s/Abc_123?tempkey=x", ""},
		{"https://mp.weixin.qq.com/s/Abc_123?a=%eg", ""},
	} {
		if got := (Target{Kind: "article", ArticleURL: tc.input}).value(); got != tc.want {
			t.Errorf("文章地址 %q 得到 %q，预期 %q", tc.input, got, tc.want)
		}
	}
}
