// Package wish 实现心愿字段与状态规则，不替代事务中的当前身份和资源授权。
package wish

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// Grades 校验资料方提供的在读年级字典，不从年份或输入文本推导枚举。
type Grades interface {
	Allows(context.Context, string) (bool, error)
}

type versionedGrades interface {
	ValidateVersion(ctx context.Context, version int64, grade string) error
}

// IdentityTags 的空指针表示未填写；主动选择保密仍保留 undisclosed。
type IdentityTags struct {
	Campus *string `json:"campus,omitempty"`
	Grade  *string `json:"grade,omitempty"`
	Gender *string `json:"gender,omitempty"`
}

// ContentInput 保留默认字段是否省略的区别，显式零天和空报答方式不能使用默认值兜底。
type ContentInput struct {
	TaskBoxEventID              string        `json:"task_box_event_id,omitempty"`
	ExpectedTaskBoxEventVersion int64         `json:"expected_task_box_event_version,omitempty"`
	Topics                      []string      `json:"topics,omitzero"`
	TitleTopics                 []string      `json:"title_topics,omitzero"`
	ImageIDs                    []string      `json:"image_ids,omitempty"`
	IdentityMode                string        `json:"identity_mode,omitempty"`
	Title                       string        `json:"title,omitempty"`
	RewardText                  string        `json:"reward_text,omitempty"`
	Category                    string        `json:"category"`
	Body                        string        `json:"body"`
	Campus                      string        `json:"campus"`
	IdentityTags                *IdentityTags `json:"identity_tags,omitempty"`
	IdentityTagsFromProfile     bool          `json:"identity_tags_from_profile,omitempty"`
	IdentityDictionaryVersion   *int64        `json:"identity_dictionary_version,omitempty"`
	RewardMethod                *string       `json:"reward_method,omitempty"`
	DurationDays                *int          `json:"duration_days,omitempty"`
}

// Content 是已通过字段规则且补齐默认值的私有内容；不得直接当作公开投影。
type Content struct {
	ImageIDs                  []string
	IdentityMode              string
	Title                     string
	RewardText                string
	Category                  string
	Body                      string
	Campus                    string
	IdentityTags              IdentityTags
	IdentityDictionaryVersion *int64 `json:"IdentityDictionaryVersion,omitempty"`
	RewardMethod              string
	DurationDays              int
}

// Policy 不拥有字典资源；年级未填写时不依赖外部字典，填写但字典缺失则失败关闭。
type Policy struct {
	grades Grades
	logger *zap.Logger
}

// NewPolicy 只构造规则服务，不读取配置、身份、字典或数据库。
func NewPolicy(logger *zap.Logger, grades Grades) (*Policy, error) {
	if logger == nil {
		return nil, command.ErrInvalid
	}
	return &Policy{grades: grades, logger: logger}, nil
}

// ValidateContent 按 Unicode 码点而非字节计算正文，不裁剪、规范化或改变用户原文。
func (p *Policy) ValidateContent(ctx context.Context, requestID string, input ContentInput) (out Content, err error) {
	start := time.Now()
	defer func() {
		if recover() != nil {
			err = command.ErrUnavailable
		}
		if err != nil {
			out = Content{
				ImageIDs:     slices.Clone(input.ImageIDs),
				IdentityMode: input.IdentityMode}
		}
		p.complete("validate_content", requestID, start, err)
	}()
	if ctx.Err() != nil {
		return out, command.ErrUnavailable
	}
	if input.Category == taskBoxCategory {
		if !TaskBoxSupported(ctx) {
			return out, command.ErrClientUpgradeRequired
		}
		if !validWishID(input.TaskBoxEventID) || input.ExpectedTaskBoxEventVersion < 1 || input.DurationDays != nil || input.RewardMethod != nil || input.RewardText != "" {
			return out, command.ErrInvalid
		}
	} else if input.TaskBoxEventID != "" || input.ExpectedTaskBoxEventVersion != 0 || !slices.Contains([]string{"help", "team", "items", "dating", "skill_exchange", "other"}, input.Category) {
		return out, command.ErrInvalid
	}
	if !campus(input.Campus) ||
		!utf8.ValidString(input.Body) ||
		strings.TrimSpace(input.Body) == "" ||
		utf8.RuneCountInString(input.Body) > 500 {
		return out, command.ErrInvalid
	}
	if input.IdentityMode == "" {
		input.IdentityMode = "named"
	}
	if input.IdentityMode != "named" && input.IdentityMode != "semi" || len(input.ImageIDs) > 3 {
		return out, command.ErrInvalid
	}
	if input.IdentityTagsFromProfile && (input.IdentityMode != "named" || input.IdentityTags != nil || input.IdentityDictionaryVersion != nil) {
		return out, command.ErrInvalid
	}
	seen := map[string]bool{}
	for _, id := range input.ImageIDs {
		if !validWishID(id) || seen[id] {
			return out, command.ErrInvalid
		}
		seen[id] = true
	}
	if input.Title == "" {
		input.Title = "未命名心愿"
	}
	if !utf8.ValidString(input.Title) || strings.TrimSpace(input.Title) == "" || utf8.RuneCountInString(input.Title) > 40 || !utf8.ValidString(input.RewardText) || utf8.RuneCountInString(input.RewardText) > 100 {
		return out, command.ErrInvalid
	}
	out = Content{
		ImageIDs:     slices.Clone(input.ImageIDs),
		IdentityMode: input.IdentityMode,
		Title:        input.Title,
		RewardText:   input.RewardText,
		Category:     input.Category,
		Body:         input.Body,
		Campus:       input.Campus,
		RewardMethod: "sincere_thanks",
		DurationDays: 7,
	}
	if input.RewardMethod != nil {
		if !slices.Contains([]string{"milk_tea", "meal", "reciprocal_gift", "skill_exchange", "sincere_thanks", "custom"}, *input.RewardMethod) {
			return out, command.ErrInvalid
		}
		out.RewardMethod = *input.RewardMethod
	}
	if out.RewardMethod == "custom" && strings.TrimSpace(out.RewardText) == "" || out.RewardMethod != "custom" && out.RewardText != "" {
		return Content{}, command.ErrInvalid
	}
	if input.Category == taskBoxCategory {
		out.DurationDays = 0
	}
	if input.DurationDays != nil {
		if *input.DurationDays < 1 || *input.DurationDays > 90 {
			return out, command.ErrInvalid
		}
		out.DurationDays = *input.DurationDays
	}
	if tags := input.IdentityTags; tags != nil {
		if tags.Campus != nil && !campus(*tags.Campus) {
			return out, command.ErrInvalid
		}
		if tags.Gender != nil && !slices.Contains([]string{"male", "female", "undisclosed"}, *tags.Gender) {
			return out, command.ErrInvalid
		}
		if tags.Grade != nil {
			if !utf8.ValidString(*tags.Grade) || strings.TrimSpace(*tags.Grade) == "" {
				return out, command.ErrInvalid
			}
			if input.IdentityDictionaryVersion == nil {
				if p.grades == nil {
					return out, command.ErrUnavailable
				}
				allowed, failure := p.grades.Allows(ctx, *tags.Grade)
				if failure != nil || ctx.Err() != nil {
					return out, command.ErrUnavailable
				}
				if !allowed {
					return out, command.ErrInvalid
				}
			}
		}
		// 独立拷贝指针字段，调用方修改输入不能改变已校验内容。
		out.IdentityTags = copyTags(*tags)
	}
	if input.IdentityDictionaryVersion != nil {
		version := *input.IdentityDictionaryVersion
		out.IdentityDictionaryVersion = &version
		if err := p.validateVersionedIdentity(ctx, out); err != nil {
			return out, err
		}
	}
	return out, nil
}

// validateVersionedIdentity 对采用受控标签的半匿名稿复核字典，旧稿沿用原输入规则。
func (p *Policy) validateVersionedIdentity(ctx context.Context, content Content) error {
	version := content.IdentityDictionaryVersion
	if version == nil {
		return nil
	}
	tags := content.IdentityTags
	if content.IdentityMode != "semi" || *version < 1 ||
		tags.Campus == nil && tags.Gender == nil && tags.Grade == nil ||
		tags.Campus != nil && *tags.Campus == "any" {
		return command.ErrInvalid
	}
	grades, ok := p.grades.(versionedGrades)
	if !ok {
		return command.ErrModeUnavailable
	}
	grade := ""
	if tags.Grade != nil {
		grade = *tags.Grade
	}
	return grades.ValidateVersion(ctx, *version, grade)
}

func campus(value string) bool {
	return slices.Contains([]string{"wushan", "university_town", "international", "any"}, value)
}

func copyTags(tags IdentityTags) IdentityTags {
	copyValue := func(value *string) *string {
		if value == nil {
			return nil
		}
		clone := *value
		return &clone
	}
	return IdentityTags{Campus: copyValue(tags.Campus), Grade: copyValue(tags.Grade), Gender: copyValue(tags.Gender)}
}

func (p *Policy) complete(operation, requestID string, start time.Time, err error) {
	p.finish("心愿规则计算完成", operation, requestID, start, err)
}

func (p *Policy) finish(message, operation, requestID string, start time.Time, err error, fields ...zap.Field) {
	result := "success"
	if err != nil {
		result = "failure"
	}
	if len(requestID) > 128 || strings.ContainsFunc(requestID, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) {
		requestID = ""
	}
	// 只记录技术结果；调用方在各自拥有的计算或根事务结束后使用，不附带供应商原始错误。
	p.logger.Info(message, append([]zap.Field{
		zap.String("operation", operation),
		zap.String("request_id", requestID),
		zap.String("result", result),
		zap.Duration("duration", time.Since(start)),
	}, fields...)...)
}
