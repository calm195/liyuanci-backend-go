package wish

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/google/uuid"
)

// 覆盖独立字段的真实保存、版本和能力投影，尤其区分旧客户端省略与新版显式清空。
func TestPostgresStructuredTopicDraft(t *testing.T) {
	f := lifecycleSetup(t)
	ctx := contentquery.WithTopicsCapability(context.Background(), true)
	input := draftInput()
	decode := func(input *ContentInput, data string) {
		t.Helper()
		if e := json.Unmarshal([]byte(data), input); e != nil {
			t.Fatal(e)
		}
	}
	decode(&input, `{"topics":["＃ＡＩ","#ai","#读书"],"title_topics":["#ai"]}`)
	key := uuid.NewString()
	created, e := f.service.Create(ctx, f.token, key, "topics", input)
	if e != nil {
		t.Fatal(e)
	}
	retry, e := f.service.Create(ctx, f.token, key, "topics", input)
	if e != nil || retry.ID != created.ID {
		t.Fatal("原请求未重放", e)
	}
	check := func(capable bool, want []string, titles []string) {
		t.Helper()
		got, e := f.service.Detail(contentquery.WithTopicsCapability(ctx, capable), f.token, "", created.ID)
		if e != nil {
			t.Fatal(e)
		}
		b, e := json.Marshal(got)
		if e != nil {
			t.Fatal(e)
		}
		var row struct {
			Own struct {
				Topics []string `json:"topics"`
				Titles []string `json:"title_topics"`
			} `json:"own_content"`
		}
		if e = json.Unmarshal(b, &row); e != nil {
			t.Fatal(e)
		}
		if (row.Own.Topics == nil) != (want == nil) || !slices.Equal(row.Own.Topics, want) || !slices.Equal(row.Own.Titles, titles) {
			t.Fatalf("话题回填不符: %+v", row.Own)
		}
	}
	check(true, []string{"＃ＡＩ", "#读书"}, []string{"＃ＡＩ"})
	check(false, nil, nil)
	changed := draftInput()
	decode(&changed, `{"topics":[],"title_topics":[]}`)
	if _, e = f.service.Create(ctx, f.token, key, "topics", changed); e == nil {
		t.Fatal("不同话题误重放旧回执")
	}
	old := draftInput()
	old.Body = "旧端改正文 #新增"
	updated, e := f.service.Update(contentquery.WithTopicsCapability(ctx, false), f.token, uuid.NewString(), "", created.ID, UpdateInput{ContentInput: old, ExpectedVersion: created.Version})
	if e != nil {
		t.Fatal(e)
	}
	check(true, []string{"＃ＡＩ", "#读书", "#新增"}, []string{"＃ＡＩ"})
	_, e = f.service.Update(ctx, f.token, uuid.NewString(), "", created.ID, UpdateInput{ContentInput: changed, ExpectedVersion: updated.Version})
	if e != nil {
		t.Fatal(e)
	}
	check(true, []string{}, []string{})
}
