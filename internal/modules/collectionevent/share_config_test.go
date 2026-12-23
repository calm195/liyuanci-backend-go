package collectionevent

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// TestShareWriteWire 拒绝省略的布尔值、重复键、跨动作字段和大小写歧义。
func TestShareWriteWire(t *testing.T) {
	config := defaultShareConfig()
	encoded, err := json.Marshal(ShareWrite{ExpectedVersion: 1, Config: &config})
	if err != nil {
		t.Fatal(err)
	}
	var good ShareWrite
	if err := json.Unmarshal(encoded, &good); err != nil || good.validate("save_draft") != nil {
		t.Fatal("含显式零值的初始版本无效", err)
	}
	for _, change := range []struct{ old, new string }{
		{`"expected_revision":0,`, ""},
		{`"expected_revision":0`, `"expected_revision":null`},
		{`"expected_revision"`, `"Expected_Revision"`},
		{`"story":false`, `"story":null`},
		{`"story":false`, `"story":false,"story":false`},
		{`"enabled":true,`, ""},
		{`"brand":true,`, ""},
		{`"brand":true`, `"brand":true,"story_link":true`},
		{`"builtin":"pond"`, `"builtin":"pond","image_asset_id":""`},
		{`"key":"guide"`, `"key":"guide","path":"pages/home"`},
	} {
		body := strings.Replace(string(encoded), change.old, change.new, 1)
		if body == string(encoded) || json.Unmarshal([]byte(body), new(ShareWrite)) == nil {
			t.Errorf("未拒绝歧义输入 %q -> %q", change.old, change.new)
		}
	}
	if good.validate("publish") == nil || good.validate("rollback") == nil {
		t.Fatal("发布或回滚接受了客户端提交的配置")
	}
}

// TestShareTextAndSections 文案按 Unicode 计长，关闭栏目也要校验，主图不得同时传内置值和素材。
func TestShareTextAndSections(t *testing.T) {
	config := defaultShareConfig()
	config.Slogan = "  " + strings.Repeat("🐟", 16) + " "
	if err := config.normalize(); err != nil || config.Slogan != strings.Repeat("🐟", 16) {
		t.Fatal("文案归一化或计长错误", err)
	}
	for _, value := range []string{" ", strings.Repeat("鱼", 17), "副\n标语", "头\u2028尾", "带\u202e控制", "{{name}}", "<a>", "a.org", "微信 https://t"} {
		config.Slogan = value
		var issue *ShareFieldError
		if err := config.normalize(); !errors.As(err, &issue) || issue.Field != "slogan" || !errors.Is(err, command.ErrInvalid) {
			t.Errorf("文案 %q 应被拒绝并定位字段", value)
		}
	}
	for _, mutate := range []func(*ShareConfig){
		func(c *ShareConfig) { c.Hero.ImageAssetID = "koi" },
		func(c *ShareConfig) { c.Hero.Builtin = "koi" },
		func(c *ShareConfig) { c.NativeCover = "url" },
		func(c *ShareConfig) { c.Sections[1].Key = "wish" },
		func(c *ShareConfig) { c.Sections[0] = ShareSection{Key: "wish"} },
		func(c *ShareConfig) {
			for i := range c.Sections {
				c.Sections[i].Enabled = false
			}
		},
	} {
		config = defaultShareConfig()
		mutate(&config)
		if config.normalize() == nil {
			t.Errorf("配置不应通过 %+v", config)
		}
	}
}

// TestShareRollbackBaseline 同步未改动的草稿，任何未发布修改都保留原版号与基线。
func TestShareRollbackBaseline(t *testing.T) {
	config := defaultShareConfig()
	older := defaultShareConfig()
	older.Slogan = "历史版本"
	state := shareState{version: 4, base: 2, revision: 2, draft: config, published: config}
	clean := state.advance("rollback", older)
	if clean.version != 5 || clean.base != 3 || clean.revision != 3 || clean.draft.Slogan != older.Slogan {
		t.Fatal("无未发修改时未随回滚更新草稿", clean)
	}
	state.draft.Excerpts.Wish = true
	stale := state.advance("rollback", older)
	if stale.version != 4 || stale.base != 2 || stale.revision != 3 || !stale.draft.Excerpts.Wish || stale.published.Slogan != older.Slogan {
		t.Fatal("未发修改被覆盖", stale)
	}
}
