package guide

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

const (
	guideTitleLimit     = 120
	guideBodyLimit      = 12000
	guideBlockLimit     = 500
	guideCaptionLimit   = 120
	guideReferenceLimit = 30
	guideImageLimit     = 10
	guideExcerptLimit   = 120
	guideReserved       = "\\*#>-+.![]()`_<|~"
)

// BodySpan 是单行内连续的同样式文字。
type BodySpan struct {
	Text string `json:"text"`
	Bold bool   `json:"bold"`
}

// BodyBlock 是攻略正文一行的白名单渲染字段。
type BodyBlock struct {
	Type    string      `json:"type"`
	Spans   *[]BodySpan `json:"spans,omitempty"`
	Level   int         `json:"level,omitempty"`
	Ordered *bool       `json:"ordered,omitempty"`
	Number  int         `json:"number,omitempty"`
	ImageID string      `json:"image_id,omitempty"`
	Caption *string     `json:"caption,omitempty"`
}

type guideDocument struct {
	blocks          []BodyBlock
	firstReferences map[string]int
	reviewBody      string
	excerpt         string
	hasVisibleText  bool
}

func guideRejection(code string, block, position *int) *command.LocatedRejection {
	return &command.LocatedRejection{Code: code, BlockIndex: block, ImagePosition: position}
}

func normalizeGuideTitle(raw string) (string, error) {
	title := strings.TrimFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' })
	if !validGuideLine(title, false) {
		return "", guideRejection("GUIDE_MARKDOWN_INVALID", nil, nil)
	}
	if utf8.RuneCountInString(title) > guideTitleLimit {
		return "", guideRejection("GUIDE_TITLE_LIMIT", nil, nil)
	}
	return title, nil
}

func normalizeGuideBody(raw string) string {
	return strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
}

func validGuideLine(line string, allowTab bool) bool {
	return utf8.ValidString(line) && strings.IndexFunc(line, func(r rune) bool {
		return r == '\u2028' || r == '\u2029' || (unicode.IsControl(r) && !(allowTab && r == '\t'))
	}) == -1
}

func visibleGuideText(text string) bool {
	return strings.IndexFunc(text, func(r rune) bool {
		return r != '\u2800' && !unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) &&
			(unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsPunct(r) || unicode.IsSymbol(r))
	}) >= 0
}

func guideImagePositions(ids []string) (map[string]int, error) {
	if ids == nil {
		return nil, guideRejection("GUIDE_IMAGE_LIST_INVALID", nil, nil)
	}
	positions := make(map[string]int, min(len(ids), guideImageLimit))
	for i, id := range ids {
		if i == guideImageLimit {
			return nil, guideRejection("GUIDE_IMAGE_LIMIT", nil, new(i))
		}
		if _, seen := positions[id]; seen || !validID(id) {
			return nil, guideRejection("GUIDE_IMAGE_LIST_INVALID", nil, new(i))
		}
		positions[id] = i
	}
	return positions, nil
}

// parseGuideBody 逐行验证规范正文，同时派生审核全文、摘要及原位诊断数据。
func parseGuideBody(body string, ids []string) (guideDocument, error) {
	positions, err := guideImagePositions(ids)
	if err != nil {
		return guideDocument{}, err
	}
	out := guideDocument{blocks: []BodyBlock{}, firstReferences: make(map[string]int, len(ids))}
	if body == "" {
		return out, nil
	}
	var reviewBody, excerptText strings.Builder
	number, references, runes := 0, 0, 0
	for index, line := range strings.SplitN(body, "\n", guideBlockLimit+1) {
		if index == guideBlockLimit {
			return out, guideRejection("GUIDE_BLOCK_LIMIT", new(index), nil)
		}
		if index != 0 {
			runes++
			reviewBody.WriteByte('\n')
		}
		runes += utf8.RuneCountInString(line)
		if runes > guideBodyLimit {
			return out, guideRejection("GUIDE_BODY_LIMIT", new(index), nil)
		}
		if !validGuideLine(line, true) {
			return out, guideRejection("GUIDE_MARKDOWN_INVALID", new(index), nil)
		}
		if strings.HasPrefix(line, "![") {
			block, err := parseGuideImage(line, index, references, positions)
			if err != nil {
				return out, err
			}
			if _, exists := out.firstReferences[block.ImageID]; !exists {
				out.firstReferences[block.ImageID] = index
			}
			out.blocks = append(out.blocks, block)
			reviewBody.WriteString(*block.Caption)
			number = 0
			references++
			continue
		}
		block, decoded, valid := parseGuideText(line, number+1)
		if !valid {
			return out, guideRejection("GUIDE_MARKDOWN_INVALID", new(index), nil)
		}
		number = block.Number
		out.blocks = append(out.blocks, block)
		reviewBody.WriteString(decoded)
		excerptText.WriteString(decoded)
		excerptText.WriteByte('\n')
		out.hasVisibleText = out.hasVisibleText || visibleGuideText(decoded)
	}
	out.reviewBody = reviewBody.String()
	if out.hasVisibleText {
		out.excerpt = strings.Join(strings.Fields(excerptText.String()), " ")
		if utf8.RuneCountInString(out.excerpt) > guideExcerptLimit {
			out.excerpt = string([]rune(out.excerpt)[:guideExcerptLimit])
		}
	}
	return out, nil
}

func parseGuideText(line string, nextNumber int) (block BodyBlock, decoded string, valid bool) {
	if line == "" {
		return BodyBlock{Type: "blank"}, "", true
	}
	text := line
	block.Type = "paragraph"
	step := strconv.Itoa(nextNumber) + ". "
	switch {
	case strings.HasPrefix(line, "## "):
		block.Type, block.Level, text = "heading", 2, line[3:]
	case strings.HasPrefix(line, "### "):
		block.Type, block.Level, text = "heading", 3, line[4:]
	case strings.HasPrefix(line, "> "):
		block.Type, text = "quote", line[2:]
	case strings.HasPrefix(line, "- "):
		block.Type, block.Ordered, text = "list_item", new(false), line[2:]
	case strings.HasPrefix(line, step):
		block.Type, block.Ordered, block.Number, text = "list_item", new(true), nextNumber, line[len(step):]
	}
	spans, decoded, valid := parseGuideSpans(text, true)
	block.Spans = &spans
	return block, decoded, valid
}

func parseGuideImage(line string, index, references int, positions map[string]int) (BodyBlock, error) {
	// 找到未被转义的图注结尾。图注与图片地址分别按各自语法校验。
	end := 2
	for end < len(line) && line[end] != ']' {
		if line[end] == '\\' {
			end++
		}
		end++
	}
	const targetPrefix = "](guide-image:"
	if end >= len(line) || !strings.HasPrefix(line[end:], targetPrefix) || !strings.HasSuffix(line, ")") {
		return BodyBlock{}, guideRejection("GUIDE_IMAGE_TARGET_INVALID", new(index), nil)
	}
	id := line[end+len(targetPrefix) : len(line)-1]
	if !validID(id) {
		return BodyBlock{}, guideRejection("GUIDE_IMAGE_TARGET_INVALID", new(index), nil)
	}
	position, listed := positions[id]
	if !listed {
		return BodyBlock{}, guideRejection("GUIDE_IMAGE_INVALID", new(index), nil)
	}
	_, caption, valid := parseGuideSpans(line[2:end], false)
	if !valid {
		return BodyBlock{}, guideRejection("GUIDE_MARKDOWN_INVALID", new(index), new(position))
	}
	if utf8.RuneCountInString(caption) > guideCaptionLimit {
		return BodyBlock{}, guideRejection("GUIDE_CAPTION_LIMIT", new(index), new(position))
	}
	if references == guideReferenceLimit {
		return BodyBlock{}, guideRejection("GUIDE_REFERENCE_LIMIT", new(index), new(position))
	}
	return BodyBlock{Type: "image", ImageID: id, Caption: &caption}, nil
}

func parseGuideSpans(value string, allowBold bool) ([]BodySpan, string, bool) {
	spans := []BodySpan{}
	var text, decoded strings.Builder
	bold := false
	flush := func() {
		if text.Len() == 0 {
			return
		}
		part := text.String()
		decoded.WriteString(part)
		if last := len(spans) - 1; last >= 0 && spans[last].Bold == bold {
			spans[last].Text += part
		} else {
			spans = append(spans, BodySpan{Text: part, Bold: bold})
		}
		text.Reset()
	}
	for i := 0; i < len(value); i++ {
		switch ch := value[i]; {
		case ch == '\\':
			i++
			if i == len(value) || strings.IndexByte(guideReserved, value[i]) < 0 {
				return nil, "", false
			}
			text.WriteByte(value[i])
		case allowBold && ch == '*' && i+1 < len(value) && value[i+1] == '*':
			if bold && text.Len() == 0 {
				return nil, "", false
			}
			flush()
			bold = !bold
			i++
		case strings.IndexByte(guideReserved, ch) >= 0:
			return nil, "", false
		default:
			text.WriteByte(ch)
		}
	}
	if bold {
		return nil, "", false
	}
	flush()
	return spans, decoded.String(), true
}
