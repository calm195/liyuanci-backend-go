package moderation

import (
	"context"
	"encoding/json"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// ActivityTextChecker 复用当前双词库与匹配规则，缓存仅绑定不可变词库版本。
// 活动资料仍须人工审核；高风险文本在落入活动资料前拒绝，不伪造普通审核任务。
type ActivityTextChecker struct{ cache wordlistCache }

// Check 在调用方已授权事务中读取有效规则，缺失依赖时失败关闭。
func (c *ActivityTextChecker) Check(ctx context.Context, db *gorm.DB, body string) error {
	snapshot, err := readCachedRules(db.WithContext(ctx), &c.cache)
	if err != nil || snapshot.builtin.ID == "" {
		// 旧审核读取器兼容未初始化内置词库的独立夹具；新活动不继承该降级路径。
		return command.ErrUnavailable
	}
	matcher, err := c.cache.compile(snapshot)
	if err != nil {
		return command.ErrUnavailable
	}
	evaluation := matcher.scan(body)
	if evaluation.routesTo("crisis") || evaluation.routesTo("ordinary_violation") {
		return command.ErrReviewPending
	}
	return nil
}

// ScanTrait 为特质独立审核保留真实词库命中证据；任何命中均交由人工处理。
func (c *ActivityTextChecker) ScanTrait(ctx context.Context, db *gorm.DB, body string) (bool, json.RawMessage, error) {
	snapshot, err := readCachedRules(db.WithContext(ctx), &c.cache)
	if err != nil || snapshot.builtin.ID == "" {
		return false, nil, command.ErrUnavailable
	}
	matcher, err := c.cache.compile(snapshot)
	if err != nil {
		return false, nil, command.ErrUnavailable
	}
	evaluation := matcher.scan(body)
	evidence, err := json.Marshal(struct {
		WordlistEvaluation
		Versions [4]string `json:"wordlist_versions"`
	}{evaluation, snapshot.versionIDs()})
	return len(evaluation.Matches) > 0 || len(evaluation.Routes) > 0, evidence, err
}

// ScanReview 核对每个独立文本字段的有效词库，任意命中均需人工复核。
func (c *ActivityTextChecker) ScanReview(ctx context.Context, db *gorm.DB, fields []string) (bool, error) {
	db = db.WithContext(ctx)
	// 自动发布与生效词库切换串行，避免使用已停用的规则作出批准决定。
	var heads []entity.WordlistHead
	err := db.Clauses(clause.Locking{Strength: "SHARE"}).
		Where("kind IN ?", []string{"crisis", "school", "ordinary_violation", builtinKind}).
		Order("kind").Find(&heads).Error
	if err != nil || len(heads) != 4 {
		return false, command.ErrUnavailable
	}
	snapshot, err := readCachedRules(db, &c.cache)
	if err != nil || snapshot.builtin.ID == "" {
		return false, command.ErrUnavailable
	}
	matcher, err := c.cache.compile(snapshot)
	if err != nil {
		return false, command.ErrUnavailable
	}
	for _, body := range fields {
		evaluation := matcher.scan(body)
		if len(evaluation.Matches) > 0 || len(evaluation.Routes) > 0 {
			return true, nil
		}
	}
	return false, nil
}
