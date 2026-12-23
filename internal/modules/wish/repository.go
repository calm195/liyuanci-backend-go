package wish

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// createDraftRows 只使用命令根事务；延迟外键允许聚合和首个内容版本在提交时一起建立。
// 检测器尚未执行，pending 是稳定的未检测标识，不能当成真实检测版本或通过结论。
func createDraftRows(ctx context.Context, db *gorm.DB, now time.Time, id, registryID, owner string, plan DraftPlan, cipher, topicsCipher json.RawMessage) error {
	db = db.WithContext(ctx)
	next := plan.Transition.Next
	// 显式写入 NULL，避免 ORM 将任务盒的无期限替换成普通心愿默认七天。
	if err := db.Model(&entity.Wish{}).Create(map[string]any{
		"id": id, "owner_id": owner, "state": string(next.State), "version": next.Version,
		"current_content_version": next.ContentVersion, "duration_days": storedDuration(next),
		"category": plan.Content.Category, "campus": plan.Content.Campus, "identity_mode": plan.Content.IdentityMode,
		"restriction_epoch": next.RestrictionEpoch, "created_at": now,
		"task_box_event_id": plan.TaskBoxEventID, "task_box_epoch": plan.TaskBoxEpoch,
	}).Error; err != nil {
		return err
	}
	if err := db.Create(&entity.WishVersion{
		TopicsCipher: topicsCipher, WishID: id, ContentVersion: next.ContentVersion, BodyCipher: cipher,
		IdentityTags: json.RawMessage(`{}`), RewardMethod: plan.Content.RewardMethod,
		ModerationStatus: "pending", SchoolDetectionVersion: "pending", SchoolDetectionState: "pending",
	}).Error; err != nil {
		return err
	}
	return db.Create(&entity.ContentRegistry{
		ID: registryID, Kind: "wish", EntityID: id, AuthorID: owner, ContentVersion: next.ContentVersion,
		Status: "pending", SchoolDetectionVersion: "pending", SchoolDetectionState: "pending",
	}).Error
}

// resolveCreated 不锁历史结果以免逆序取锁；作者 guard 已串行化同作者命令。
// 只读当前归属和版本，截止时直接投影过期；删除或转移后拒绝重放，不从回执重建正文或对象。
func resolveCreated(ctx context.Context, db *gorm.DB, id, owner string) (CreatedDraft, error) {
	var row entity.Wish
	err := db.WithContext(ctx).Select("id,version,task_box_event_id,COALESCE(revision_content_version,current_content_version) AS current_content_version,CASE WHEN state='published' AND expires_at<=clock_timestamp() THEN 'expired' ELSE state END AS state").
		Where(
			"id=? AND owner_id=? AND draft_deleted_at IS NULL",
			id,
			owner,
		).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return CreatedDraft{}, command.ErrNotFound
	}
	if err != nil {
		return CreatedDraft{}, err
	}
	return CreatedDraft{
		TaskBoxEventID: row.TaskBoxEventID,
		ID:             row.ID,
		Version:        row.Version,
		ContentVersion: row.CurrentContentVersion,
		State:          State(row.State),
	}, nil
}
