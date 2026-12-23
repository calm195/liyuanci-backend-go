package contentquery

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// VersionTopics 随正文版本保存原始次序和拼写。nil 为旧格式，空数组表示主动清空。
type VersionTopics struct {
	Topics      []string `json:"topics"`
	TitleTopics []string `json:"title_topics"`
}

type topicCapabilityKey struct{}
type hiddenResponseTopicsKey struct{}

// WithTopicsCapability 标记本次请求能否接收独立话题字段。
func WithTopicsCapability(ctx context.Context, supported bool) context.Context {
	return context.WithValue(ctx, topicCapabilityKey{}, supported)
}

// WithHiddenResponseTopics 暂时隐藏当前请求的独立话题投影，保留存储与索引。
func WithHiddenResponseTopics(ctx context.Context) context.Context {
	return context.WithValue(ctx, hiddenResponseTopicsKey{}, true)
}

// TopicsEnabled 针对公开客户端按协议选择展示，内部调用默认读取完整投影。
func TopicsEnabled(ctx context.Context) bool {
	value, ok := ctx.Value(topicCapabilityKey{}).(bool)
	return !ok || value
}

var topicPattern = regexp.MustCompile(`[#＃][\pL\pN_]+`)

func topicKey(s string) string {
	loc := topicPattern.FindStringIndex(s)
	if loc == nil || loc[0] != 0 || loc[1] != len(s) || utf8.RuneCountInString(s) > 21 {
		return ""
	}
	_, n := utf8.DecodeRuneInString(s)
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return r
	}, norm.NFKC.String(s[n:]))
}

// ParsedTopics 提取旧版本原文中的话题，保留第一处的拼写与次序。
func ParsedTopics(text string) []string {
	found := []string{}
	seen := map[string]bool{}
	for _, label := range topicPattern.FindAllString(text, -1) {
		if key := topicKey(label); key != "" && !seen[key] {
			found = append(found, label)
			seen[key] = true
		}
	}
	return found
}

func normalizeTopics(input VersionTopics) (VersionTopics, error) {
	if input.Topics == nil {
		if input.TitleTopics != nil {
			return VersionTopics{}, command.ErrInvalid
		}
		return VersionTopics{}, nil
	}
	out := VersionTopics{Topics: []string{}, TitleTopics: []string{}}
	seen := map[string]string{}
	titles := map[string]bool{}
	for _, label := range input.Topics {
		key := topicKey(label)
		if key == "" {
			return VersionTopics{}, command.ErrInvalid
		}
		if _, ok := seen[key]; !ok {
			seen[key] = label
			out.Topics = append(out.Topics, label)
		}
	}
	for _, label := range input.TitleTopics {
		key := topicKey(label)
		if _, ok := seen[key]; !ok || key == "" {
			return VersionTopics{}, command.ErrInvalid
		}
		titles[key] = true
	}
	for _, label := range out.Topics {
		if titles[topicKey(label)] {
			out.TitleTopics = append(out.TitleTopics, label)
		}
	}
	return out, nil
}

func topicTable(kind string) (table, idColumn, versionColumn string) {
	switch kind {
	case "wish":
		return "public.wish_versions", "wish_id", "content_version"
	case "story":
		return "public.story_versions", "wish_id", "story_version"
	case "whisper_post":
		return "public.whisper_post_versions", "post_id", "content_version"
	}
	return "", "", ""
}

func topicBinding(kind, id string, version int64) securedata.Binding {
	return securedata.Binding{Purpose: kind + "_topics", ObjectID: id, Version: uint64(version)}
}

// ReadVersionTopics 解密指定版本的话题，调用方先验证读取该私有版本的资格。
func ReadVersionTopics(ctx context.Context, db *gorm.DB, codec *securedata.Codec, kind, id string, version int64) (out VersionTopics, err error) {
	table, col, ver := topicTable(kind)
	if table == "" {
		return out, command.ErrInvalid
	}
	var row struct{ TopicsCipher json.RawMessage }
	if err = db.WithContext(ctx).Table(table).Select("topics_cipher").Where(col+"=? AND "+ver+"=?", id, version).Take(&row).Error; err != nil {
		return out, err
	}
	return DecodeVersionTopics(ctx, codec, kind, id, version, row.TopicsCipher)
}

// DecodeVersionTopics 只在调用方验证当前私有版本授权后解密已批取的话题。
func DecodeVersionTopics(ctx context.Context, codec *securedata.Codec, kind, id string, version int64, cipher json.RawMessage) (out VersionTopics, err error) {
	if len(cipher) == 0 {
		return out, nil
	}
	var env securedata.Envelope
	if json.Unmarshal(cipher, &env) != nil {
		return out, command.ErrUnavailable
	}
	b, e := codec.Decrypt(ctx, topicBinding(kind, id, version), env)
	if e != nil {
		return out, e
	}
	defer clear(b)
	if json.Unmarshal(b, &out) != nil || out.Topics == nil {
		return VersionTopics{}, command.ErrUnavailable
	}
	return out, nil
}

// TopicsForWrite 对无独立字段的旧端编辑保留既有话题，并合并本次原文中新增的井号词。
func TopicsForWrite(ctx context.Context, db *gorm.DB, codec *securedata.Codec, kind, id string, prior int64, in VersionTopics, title, body string) (VersionTopics, error) {
	if in.Topics != nil || in.TitleTopics != nil || prior == 0 {
		return normalizeTopics(in)
	}
	old, e := ReadVersionTopics(ctx, db, codec, kind, id, prior)
	if e != nil || old.Topics == nil {
		return old, e
	}
	titles := ParsedTopics(title)
	old.Topics = append(old.Topics, titles...)
	old.Topics = append(old.Topics, ParsedTopics(body)...)
	old.TitleTopics = append(old.TitleTopics, titles...)
	return normalizeTopics(old)
}

// SealTopics 将话题密文绑定至所属内容、版本和用途。
func SealTopics(ctx context.Context, codec *securedata.Codec, kind, id string, version int64, topics VersionTopics) (json.RawMessage, error) {
	if topics.Topics == nil {
		return nil, nil
	}
	b, e := json.Marshal(topics)
	if e != nil {
		return nil, e
	}
	defer clear(b)
	env, e := codec.Encrypt(ctx, topicBinding(kind, id, version), b)
	if e != nil {
		return nil, e
	}
	return json.Marshal(env)
}

// PublicTopicValues 返回与同版本审核正文一起发布的话题列。
func PublicTopicValues(v VersionTopics) map[string]any {
	encode := func(s []string) any {
		if s == nil {
			return nil
		}
		b, _ := json.Marshal(s)
		return json.RawMessage(b)
	}
	return map[string]any{"public_topics": encode(v.Topics), "public_title_topics": encode(v.TitleTopics)}
}

// DecodePublicTopics 读取已审版本的话题，并保留未知与显式清空的差别。
func DecodePublicTopics(topics, titleTopics json.RawMessage) (out VersionTopics, err error) {
	if len(topics) == 0 {
		return out, nil
	}
	if json.Unmarshal(topics, &out.Topics) != nil || len(titleTopics) > 0 && json.Unmarshal(titleTopics, &out.TitleTopics) != nil {
		return VersionTopics{}, command.ErrUnavailable
	}
	return out, nil
}

// ResponseTopics 只向声明支持独立话题的客户端返回附加结构。
func ResponseTopics(ctx context.Context, raw, titleRaw json.RawMessage) (VersionTopics, error) {
	if !TopicsEnabled(ctx) {
		return VersionTopics{}, nil
	}
	if hidden, _ := ctx.Value(hiddenResponseTopicsKey{}).(bool); hidden {
		return VersionTopics{Topics: []string{}, TitleTopics: []string{}}, nil
	}
	return DecodePublicTopics(raw, titleRaw)
}

// IncludesTopic 判断公开话题拼写是否等价于聚合表中的规范化键。
func IncludesTopic(labels []string, key string) bool {
	for _, label := range labels {
		if topicKey(label) == key {
			return true
		}
	}
	return false
}

// TopicDisplay 清理已识别话题的旧写法，句内词义和标点继续保留。
// 历史版本无独立数组时按旧解析规则选择，显式空数组表示原文无需处理。
func TopicDisplay(text string, labels []string) string {
	if !strings.ContainsAny(text, "#＃") || labels != nil && len(labels) == 0 {
		return text
	}
	selected := make(map[string]bool, len(labels))
	for _, label := range labels {
		selected[topicKey(label)] = true
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	hasMatches := false
	for _, line := range lines {
		matches := topicPattern.FindAllStringIndex(line, -1)
		recognized := matches[:0]
		for _, span := range matches {
			key := topicKey(line[span[0]:span[1]])
			if key != "" && (labels == nil || selected[key]) {
				recognized = append(recognized, span)
			}
		}
		if len(recognized) == 0 {
			out = append(out, line)
			continue
		}
		hasMatches = true
		if clean := topicDisplayLine(line, recognized); strings.TrimSpace(clean) != "" {
			out = append(out, clean)
		}
	}
	if !hasMatches {
		return text
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// topicDisplayLine 保留句中话题的词义，将行首独立话题和文末话题组移到话题行。
func topicDisplayLine(line string, matches [][]int) string {
	var out strings.Builder
	from := 0
	gap := func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("、，,", r) }
	for i := 0; i < len(matches); i++ {
		start, end := matches[i][0], matches[i][1]
		for i+1 < len(matches) && strings.TrimFunc(line[end:matches[i+1][0]], gap) == "" {
			i++
			end = matches[i][1]
		}
		before, after := line[from:start], line[end:]
		first, _ := utf8.DecodeRuneInString(after)
		last, _ := utf8.DecodeLastRuneInString(before)
		switch {
		case strings.TrimSpace(line[:start]) == "" && (strings.TrimSpace(after) == "" || unicode.IsSpace(first)):
			from = len(line) - len(strings.TrimLeftFunc(after, unicode.IsSpace))
		case strings.TrimSpace(after) == "" && (unicode.IsSpace(last) || strings.ContainsRune("。！？；，、：.!?;,:", last)):
			out.WriteString(strings.TrimRightFunc(before, unicode.IsSpace))
			from = len(line)
		default:
			out.WriteString(before)
			out.WriteString(strings.Map(func(r rune) rune {
				if r == '#' || r == '＃' {
					return -1
				}
				return r
			}, line[start:end]))
			from = end
		}
	}
	out.WriteString(line[from:])
	return out.String()
}
