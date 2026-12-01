package resourceplaza

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

type creditProtocolKey struct{}

// WithLearningCredits 标记已协商学分协议的当前请求，读写、嵌套投影及游标共用该标志。
func WithLearningCredits(ctx context.Context) context.Context {
	return context.WithValue(ctx, creditProtocolKey{}, true)
}

// LearningCreditsEnabled 判断此请求是否需要新版字段。
func LearningCreditsEnabled(ctx context.Context) bool {
	enabled, _ := ctx.Value(creditProtocolKey{}).(bool)
	return enabled
}

var creditFields = []string{"credits", "credit_category"}

// ValidCreditCategory 校验通选课学分类别。
func ValidCreditCategory(value string) bool {
	return slices.Contains([]string{"humanities", "science", "arts"}, value)
}

func validCourseCredits(courseType string, credits *int, category *string) bool {
	return (credits == nil || *credits > 0 && int64(*credits) <= 2147483647) &&
		(category == nil || courseType == "general_elective" && ValidCreditCategory(*category))
}

// CreditChanges 以键是否出现区分不修改与主动清空。每个非空值沿用课程字段校验。
type CreditChanges map[string]json.RawMessage

func (changes CreditChanges) validate() error {
	if len(changes) == 0 {
		return command.ErrInvalid
	}
	for field, value := range changes {
		var canonical any
		switch field {
		case "credits":
			var credits *int
			if json.Unmarshal(value, &credits) != nil || !validCourseCredits("general_elective", credits, nil) {
				return command.ErrInvalid
			}
			canonical = credits
		case "credit_category":
			var category *string
			if json.Unmarshal(value, &category) != nil || !validCourseCredits("general_elective", nil, category) {
				return command.ErrInvalid
			}
			canonical = category
		default:
			return command.ErrInvalid
		}
		// 等价的 JSON 转义应有相同的业务值与命令摘要。
		changes[field], _ = json.Marshal(canonical)
	}
	return nil
}
