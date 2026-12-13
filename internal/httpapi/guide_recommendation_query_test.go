package httpapi

import (
	"errors"
	"testing"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

func TestRecommendationListQuery(t *testing.T) {
	cursor, limit, filters, err := recommendationListQuery("keyword=%E7%94%9F%E6%B4%BB%25&category=life&scope=home&cursor=abc&limit=3")
	if err != nil || cursor != "abc" || limit != 3 || filters.Keyword != "生活%" ||
		filters.Category != "life" || filters.Scope != "home" {
		t.Fatalf("推荐查询解析异常：%q, %d, %+v, %v", cursor, limit, filters, err)
	}
	for _, query := range []string{
		"scope=home&scope=all", "keyword=%ZZ", "category=life&category=food",
		"cursor=a&cursor=b", "status=pending", "limit=51",
	} {
		t.Run(query, func(t *testing.T) {
			_, _, _, err := recommendationListQuery(query)
			if !errors.Is(err, command.ErrInvalid) {
				t.Fatalf("无效查询应被拒绝，实际错误：%v", err)
			}
		})
	}
}
