package guide

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

const guideMarkdownFixture = "testdata/community-optimization.v8.markdown.json"

// TestSharedMarkdownFixtureMatchesContract 在联合工作区检查同版本摘录，独立仓仍能执行样例。
func TestSharedMarkdownFixtureMatchesContract(t *testing.T) {
	contract, err := os.ReadFile("../../../../docs/contracts/community-optimization.v8.examples.json")
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("独立后端仓没有同级契约仓")
	}
	if err != nil {
		t.Fatal(err)
	}
	mirror, err := os.ReadFile(guideMarkdownFixture)
	if err != nil {
		t.Fatal(err)
	}
	var source, copied map[string]any
	if err := json.Unmarshal(contract, &source); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(mirror, &copied); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"version", "documents", "limits"} {
		if !reflect.DeepEqual(source[key], copied[key]) {
			t.Errorf("共享攻略样例的 %s 与契约不一致", key)
		}
	}
}

// TestSharedMarkdownContract 验证白名单正文和容量样例的服务端投影及零起错误位置。
func TestSharedMarkdownContract(t *testing.T) {
	data, err := os.ReadFile(guideMarkdownFixture)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version   string
		Documents []struct {
			ID, Source string
			ImageIDs   []string `json:"image_ids"`
			Expect     struct {
				Body    string
				Blocks  []BodyBlock `json:"body_blocks"`
				Visible bool        `json:"body_valid"`
				Review  string      `json:"review_body"`
				Excerpt string
			}
		}
		Limits []struct {
			ID       string
			ImageIDs []string `json:"image_ids"`
			Generate struct {
				Field, Repeat, Prefix, Suffix string
				Count                         int
			}
			Expect struct {
				Save    bool
				Excerpt *string
				command.LocatedRejection
			}
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != "v8" || len(fixture.Documents) == 0 || len(fixture.Limits) == 0 {
		t.Fatal("共享攻略样例缺少 v8 正文或容量用例")
	}
	for _, sample := range fixture.Documents {
		t.Run(sample.ID, func(t *testing.T) {
			body := normalizeGuideBody(sample.Source)
			doc, err := parseGuideBody(body, sample.ImageIDs)
			if err != nil || body != sample.Expect.Body || !reflect.DeepEqual(doc.blocks, sample.Expect.Blocks) ||
				doc.hasVisibleText != sample.Expect.Visible || doc.reviewBody != sample.Expect.Review || doc.excerpt != sample.Expect.Excerpt {
				t.Fatalf("攻略正文投影与契约不同：%+v，%v", doc, err)
			}
		})
	}
	for _, sample := range fixture.Limits {
		t.Run(sample.ID, func(t *testing.T) {
			body, title := "出发", "入馆路线"
			field := sample.Generate
			value := field.Prefix + strings.Repeat(field.Repeat, field.Count) + field.Suffix
			switch field.Field {
			case "title":
				title = value
			case "body":
				body = value
			case "":
				// 直接使用样例的配图清单。
			default:
				t.Fatalf("未识别的输入字段 %q", field.Field)
			}
			_, err := normalizeGuideTitle(title)
			var doc guideDocument
			if err == nil {
				doc, err = parseGuideBody(normalizeGuideBody(body), sample.ImageIDs)
			}
			if sample.Expect.Save {
				if err != nil || (sample.Expect.Excerpt != nil && doc.excerpt != *sample.Expect.Excerpt) {
					t.Fatalf("容量上限内的正文与契约不同：%v", err)
				}
				return
			}
			var rejection *command.LocatedRejection
			if !errors.As(err, &rejection) || rejection.Code != sample.Expect.Code ||
				!samePosition(rejection.BlockIndex, sample.Expect.BlockIndex) || !samePosition(rejection.ImagePosition, sample.Expect.ImagePosition) {
				t.Fatalf("容量错误与契约不同：%#v，%v", rejection, err)
			}
		})
	}
}
