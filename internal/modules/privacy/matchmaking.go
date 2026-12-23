package privacy

import (
	"context"
	"strings"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// matchmakingPlan 与活动写入使用相同的全部参与账号及活动锁，防止清理遗漏并发关系。
func matchmakingPlan(ctx context.Context, db *gorm.DB, id string) (p command.Discovery, err error) {
	db = db.WithContext(ctx)
	var activities []string
	if err = db.Model(&entity.MatchmakingEnrollment{}).Where("account_id=?", id).Pluck("activity_id", &activities).Error; err != nil {
		return
	}
	if err = db.Model(&entity.MatchmakingEnrollment{}).Where("activity_id IN ?", activities).Pluck("account_id", &p.Accounts).Error; err != nil {
		return
	}
	for _, activity := range activities {
		p.Resources = append(p.Resources, command.Resource{Kind: command.MatchmakingActivity, ID: activity})
	}
	return
}

// activateMatchmaking 受理注销即撤销双方访问，幸存者独立报名保留供后续人工处理。
func activateMatchmaking(ctx context.Context, db *gorm.DB, id string) error {
	db = db.WithContext(ctx)
	// 报名仍存在时先撤销所有相关预览，含已应用方案，避免清理后保留姓名与标签副本。
	// 与账号和活动共用锁序；重复恢复不重复推进已经清空的任务版本。
	activities := db.Model(&entity.MatchmakingEnrollment{}).Select("activity_id").Where("account_id=?", id)
	if err := db.Model(&entity.MatchmakingAutoJob{}).
		Where("activity_id IN (?) AND (result_cipher IS NOT NULL OR status <> 'stale')", activities).
		Updates(map[string]any{
			"result_cipher": nil,
			"status":        "stale",
			"error":         "参与成员已注销",
			"version":       gorm.Expr("version+1"),
		}).Error; err != nil {
		return err
	}
	var pairs []string
	if err := db.Model(&entity.MatchmakingMember{}).Where("account_id=?", id).Pluck("pair_id", &pairs).Error; err != nil {
		return err
	}
	// 活动锁已由accountPlan取得；仅实际解除关系时推进聚合版本，重复激活保持幂等。
	var changedActivities []string
	if err := db.Model(&entity.MatchmakingPair{}).Where("id IN ? AND status<>'ended'", pairs).
		Distinct("activity_id").Pluck("activity_id", &changedActivities).Error; err != nil {
		return err
	}
	if err := db.Model(&entity.MatchmakingPair{}).Where("id IN ? AND status<>'ended'", pairs).Updates(map[string]any{"status": "ended", "version": gorm.Expr("version+1"), "ended_at": gorm.Expr("clock_timestamp()"), "reason": "成员资格失效"}).Error; err != nil {
		return err
	}
	if err := db.Model(&entity.MatchmakingMember{}).Where("pair_id IN ? AND active", pairs).Update("active", false).Error; err != nil {
		return err
	}
	if err := db.Model(&entity.MatchmakingActivity{}).Where("id IN ?", changedActivities).
		UpdateColumn("version", gorm.Expr("version+1")).Error; err != nil {
		return err
	}
	return db.Model(&entity.MatchmakingEnrollment{}).Where("account_id=? AND status<>'withdrawn'", id).Updates(map[string]any{"status": "withdrawn", "version": gorm.Expr("version+1"), "reason": "成员资格失效"}).Error
}

func collectMatchmaking(db *gorm.DB, id string, g *cleanGraph) error {
	if err := db.Model(&entity.MatchmakingEnrollment{}).Where("account_id=?", id).Pluck("id", &g.matchmakingEnrollments).Error; err != nil {
		return err
	}
	if err := db.Model(&entity.MatchmakingMember{}).Where("account_id=?", id).Pluck("pair_id", &g.matchmakingPairs).Error; err != nil {
		return err
	}
	if err := db.Model(&entity.MatchmakingTask{}).Where("pair_id IN ?", g.matchmakingPairs).Pluck("id", &g.matchmakingTasks).Error; err != nil {
		return err
	}
	return nil
}

// AccountRemaining 在同一数据库快照中核验账号、普通副本及多态引用。
// 查询分支全部来自本地实体声明，主体参数单独绑定，恢复扫描时每账号只需一次往返。
func AccountRemaining(ctx context.Context, db *gorm.DB, id string) (int64, error) {
	var checks []string
	var values []any
	for _, spec := range []struct {
		model interface{ TableName() string }
		where string
		args  []any
	}{
		{&entity.Account{}, "id=?", []any{id}},
		{&entity.Session{}, "account_id=?", []any{id}},
		{&entity.IdentityReview{}, "account_id=?", []any{id}},
		{&entity.IdentitySecret{}, "account_id=?", []any{id}},
		{&entity.IdentityLookupClaim{}, "account_id=?", []any{id}},
		{&entity.IdentityName{}, "account_id=?", []any{id}},
		{&entity.Block{}, "owner_id=? OR target_id=?", []any{id, id}},
		{&entity.Penalty{}, "account_id=?", []any{id}},
		{&entity.Appeal{}, "account_id=?", []any{id}},
		{&entity.Report{}, "reporter_id=?", []any{id}},
		{&entity.ContentRegistry{}, "author_id=?", []any{id}},
		{&entity.ContentFavorite{}, "account_id=?", []any{id}},
		{&entity.CareCard{}, "recipient_id=?", []any{id}},
		{&entity.ResourceFeedback{}, "account_id=?", []any{id}},
		{&entity.LearningStyleIntent{}, "account_id=?", []any{id}},
		{&entity.Asset{}, "owner_id=?", []any{id}},
		{&entity.AccountAvatar{}, "owner_id=?", []any{id}},
		{&entity.StudentMediaReservation{}, "owner_id=?", []any{id}},
		{&entity.WishImage{}, "owner_id=?", []any{id}},
		{&entity.WhisperImage{}, "owner_id=?", []any{id}},
		{&entity.Wish{}, "owner_id=?", []any{id}},
		{&entity.Application{}, "applicant_id=?", []any{id}},
		{&entity.TaskBoxEntry{}, "author_id=?", []any{id}},
		{&entity.WishComment{}, "author_id=?", []any{id}},
		{&entity.Message{}, "sender_id=?", []any{id}},
		{&entity.WhisperPost{}, "owner_id=?", []any{id}},
		{&entity.WhisperComment{}, "author_id=?", []any{id}},
		{&entity.CommunityGuide{}, "owner_id=?", []any{id}},
		{&entity.CommunityGuideComment{}, "author_id=?", []any{id}},
		{&entity.CommunityGuideImage{}, "owner_id=?", []any{id}},
		{&entity.CollectionSubmission{}, "account_id=?", []any{id}},
		{&entity.LearningApplication{}, "applicant_id=?", []any{id}},
		{&entity.LearningStyleVote{}, "account_id=?", []any{id}},
		{&entity.Notification{}, "recipient_id=?", []any{id}},
		{&entity.AccessAudit{}, "subject_ref=?", []any{id}},
		{&entity.LearningCourseComment{}, "author_id=?", []any{id}},
		{&entity.LearningOfferingComment{}, "author_id=?", []any{id}},
		{&entity.Feedback{}, "account_id=?", []any{id}},
		{&entity.MatchmakingEnrollment{}, "account_id=?", []any{id}},
		{&entity.MatchmakingTraitSelection{}, "account_id=?", []any{id}},
		{&entity.MatchmakingMember{}, "account_id=?", []any{id}},
		{&entity.MatchmakingOpen{}, "account_id=?", []any{id}},
		{&entity.MatchmakingAudit{}, "actor_id=? OR subject_ref=?", []any{id, id}},
		{&entity.CommentSeal{}, "actor_id=?", []any{id}},
		{&entity.CommandReceipt{}, "actor_kind='student' AND actor_id=?", []any{id}},
	} {
		checks = append(checks, "SELECT 1 FROM "+spec.model.TableName()+" WHERE "+spec.where)
		values = append(values, spec.args...)
	}
	var total int64
	err := db.WithContext(ctx).Raw("SELECT count(*) FROM ("+strings.Join(checks, " UNION ALL ")+") residuals", values...).Scan(&total).Error
	return total, err
}
