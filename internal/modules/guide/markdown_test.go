package guide

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

const (
	imageA = "6a0e4a7b-a423-46c8-ac46-2d6b64e612c1"
	imageB = "6a0e4a7b-a423-46c8-ac46-2d6b64e612c2"
)

// TestMarkdownProjection 验证 v8 白名单、原始换行、跨加粗审核词和每处图注。
func TestMarkdownProjection(t *testing.T) {
	input := "\r\n  安**静**区  \r\n \r\n![第一处](guide-image:" + imageB + ")\r\n" +
		"![](guide-image:" + imageA + ")\n![第二处 \\[入口\\] \\\\](guide-image:" + imageB + ")\n1. 登录\n2. 选座\n- \n> 引用\n"
	body := normalizeGuideBody(input)
	doc, err := parseGuideBody(body, []string{imageA, imageB})
	if err != nil {
		t.Fatal(err)
	}
	if !doc.hasVisibleText || doc.excerpt != "安静区 登录 选座 引用" ||
		doc.reviewBody != "\n  安静区  \n \n第一处\n\n第二处 [入口] \\\n登录\n选座\n\n引用\n" ||
		doc.firstReferences[imageB] != 3 || doc.firstReferences[imageA] != 4 {
		t.Fatalf("派生结果不一致：%+v", doc)
	}
	data, err := json.Marshal(doc.blocks)
	if err != nil {
		t.Fatal(err)
	}
	expected := `[{"type":"blank"},{"type":"paragraph","spans":[{"text":"  安","bold":false},{"text":"静","bold":true},{"text":"区  ","bold":false}]},{"type":"paragraph","spans":[{"text":" ","bold":false}]},{"type":"image","image_id":"` + imageB + `","caption":"第一处"},{"type":"image","image_id":"` + imageA + `","caption":""},{"type":"image","image_id":"` + imageB + `","caption":"第二处 [入口] \\"},{"type":"list_item","spans":[{"text":"登录","bold":false}],"ordered":true,"number":1},{"type":"list_item","spans":[{"text":"选座","bold":false}],"ordered":true,"number":2},{"type":"list_item","spans":[],"ordered":false},{"type":"quote","spans":[{"text":"引用","bold":false}]},{"type":"blank"}]`
	if string(data) != expected {
		t.Fatalf("正文投影为 %s", data)
	}
	for _, sample := range []struct {
		source string
		plain  string
	}{
		{`1\. \#笔记 \*\*示例\*\* \\ \!\[外图\]\(https://example\.invalid/a\) \<img\> 📚`, `1. #笔记 **示例** \ ![外图](https://example.invalid/a) <img> 📚`},
		{"### 标题\n\n##  保持缩进", "标题\n\n 保持缩进"},
		{"**甲****乙**", "甲乙"},
	} {
		doc, err := parseGuideBody(sample.source, []string{})
		if err != nil || doc.reviewBody != sample.plain {
			t.Fatalf("正文回填失败 %q 得 %q, %v", sample.source, doc.reviewBody, err)
		}
	}
	title, err := normalizeGuideTitle("\u3000\uFEFF\t 标题 #*! \uFEFF\u2002")
	if err != nil || title != "标题 #*!" {
		t.Fatalf("标题规范化结果 %q, %v", title, err)
	}
	for _, body := range []string{"", "\n\n", "1. \n2. \n- ", "\u200B\uFEFF\u2800\u3164", "![仅图注](guide-image:" + imageA + ")"} {
		doc, err := parseGuideBody(body, []string{imageA})
		if err != nil || doc.hasVisibleText || doc.excerpt != "" || (body == "" && len(doc.blocks) != 0) {
			t.Fatalf("无可见正文识别错误 %q: %+v, %v", body, doc, err)
		}
	}
}

// TestMarkdownRejections 验证闭合错误、超限点和有序配图校验不丢失零起位置。
func TestMarkdownRejections(t *testing.T) {
	noImages := []string{}
	oneImage := []string{imageA}
	images := make([]string, 11)
	for index := range images {
		images[index] = fmt.Sprintf("7a0e4a7b-a423-46c8-ac46-%012d", index+1)
	}
	for _, sample := range []struct {
		name, body, code string
		ids              []string
		block, position  *int
	}{
		{"页面外图", "![图](https://example.invalid/a)", "GUIDE_IMAGE_TARGET_INVALID", noImages, new(0), nil},
		{"错误图片ID", "![](guide-image:" + strings.ToUpper(imageA) + ")", "GUIDE_IMAGE_TARGET_INVALID", oneImage, new(0), nil},
		{"内联外图", "前缀![](guide-image:" + imageA + ")", "GUIDE_MARKDOWN_INVALID", oneImage, new(0), nil},
		{"未转义标点", "<script>1</script>", "GUIDE_MARKDOWN_INVALID", noImages, new(0), nil},
		{"未知转义", `\q`, "GUIDE_MARKDOWN_INVALID", noImages, new(0), nil},
		{"未闭合加粗", "**缺少结尾", "GUIDE_MARKDOWN_INVALID", noImages, new(0), nil},
		{"带嵌套标记", "**外**内**尾", "GUIDE_MARKDOWN_INVALID", noImages, new(0), nil},
		{"步骤跳号", "1. 选区\n3. 入馆", "GUIDE_MARKDOWN_INVALID", noImages, new(1), nil},
		{"步骤前导零", "01. 选区", "GUIDE_MARKDOWN_INVALID", noImages, new(0), nil},
		{"未列入", "出发\n\n![](guide-image:" + imageB + ")", "GUIDE_IMAGE_INVALID", oneImage, new(2), nil},
		{"重复ID", "出发", "GUIDE_IMAGE_LIST_INVALID", []string{imageA, imageA}, nil, new(1)},
		{"空清单值", "出发", "GUIDE_IMAGE_LIST_INVALID", nil, nil, nil},
		{"非法分隔字符", "出发\u2028", "GUIDE_MARKDOWN_INVALID", noImages, new(0), nil},
		{"超正文", strings.Repeat("字", 12001), "GUIDE_BODY_LIMIT", noImages, new(0), nil},
		{"超块", strings.Repeat("段\n", 500), "GUIDE_BLOCK_LIMIT", noImages, new(500), nil},
		{"超图注", "![" + strings.Repeat("图", 121) + "](guide-image:" + imageA + ")", "GUIDE_CAPTION_LIMIT", oneImage, new(0), new(0)},
		{"超引用", strings.Repeat("![](guide-image:"+imageA+")\n", 31), "GUIDE_REFERENCE_LIMIT", oneImage, new(30), new(0)},
		{"超配图", "出发", "GUIDE_IMAGE_LIMIT", images, nil, new(10)},
	} {
		t.Run(sample.name, func(t *testing.T) {
			_, err := parseGuideBody(sample.body, sample.ids)
			var detail *command.LocatedRejection
			if !errors.As(err, &detail) || detail.Code != sample.code || !samePosition(detail.BlockIndex, sample.block) ||
				!samePosition(detail.ImagePosition, sample.position) {
				t.Fatalf("错误位置为 %#v, %v", detail, err)
			}
		})
	}
	if _, err := normalizeGuideTitle(strings.Repeat("题", 121)); err == nil || err.Error() != "GUIDE_TITLE_LIMIT" {
		t.Fatal("标题上限未检查", err)
	}
	for _, source := range []string{
		strings.Repeat("字", 12000), strings.Repeat("段\n", 499) + "尾",
		"![" + strings.Repeat("图", 120) + "](guide-image:" + imageA + ")",
		strings.Repeat("![](guide-image:"+imageA+")\n", 30) + "尾",
	} {
		if _, err := parseGuideBody(source, append(images[:9:9], imageA)); err != nil {
			t.Fatal("正好达到上限未通过", err)
		}
	}
	doc, err := parseGuideBody(strings.Repeat("甲", 119)+"📚乙", noImages)
	if err != nil || doc.excerpt != strings.Repeat("甲", 119)+"📚" {
		t.Fatal("摘要未按码点截断", doc.excerpt, err)
	}
}

func samePosition(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
