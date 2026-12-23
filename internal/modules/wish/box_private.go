package wish

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/publishingpolicy"
)

type cardQuota struct {
	Limit     int64 `json:"limit"`
	Used      int64 `json:"used"`
	Remaining int64 `json:"remaining"`
}

// boxQuota 待审含隔离中的根楼占用一个位置，作者失权或临时屏蔽不释放额度。
func boxQuota(db *gorm.DB, wishID, actor string) (cardQuota, error) {
	q := cardQuota{Limit: 2}
	err := db.Model(&boxRow{}).Where("author_id=? AND wish_id=? AND type='task' AND status IN ('pending','approved')", actor, wishID).Count(&q.Used).Error
	q.Remaining = max(0, q.Limit-q.Used)
	return q, err
}

func newCard(row boxRow) bool {
	return row.Type == "task" && row.SealedPreviewVersion != nil && *row.SealedPreviewVersion == 1
}

func personalCard(row boxRow, actor string) bool {
	return newCard(row) && row.AuthorID == actor && row.ParentID == nil &&
		(row.Status == "pending" && (row.Screening == "queued" || row.Screening == "clear") ||
			row.Status == "approved" && row.Screening == "clear")
}

func checkPrivateCard(ctx context.Context, db *gorm.DB, a aggregate, row boxRow, actor string, now time.Time) error {
	if !personalCard(row, actor) || a.row.OwnerID == actor || a.row.ID != row.WishID {
		return command.ErrNotFound
	}
	ok, err := wishCommentActorAllowed(ctx, db, actor, a.row.OwnerID, now)
	if err != nil {
		return err
	}
	if !ok {
		return command.ErrNotFound
	}
	if row.NicknameVersion != nil {
		var valid bool
		if err = db.Raw(`SELECT EXISTS(SELECT 1 FROM public.whisper_nickname_versions n
			WHERE n.account_id=? AND n.nickname_version=? AND n.review_state='approved'
			AND n.revoked_at IS NULL AND n.public_label IS NOT NULL
			AND NOT EXISTS(SELECT 1 FROM public.content_restrictions x WHERE x.content_id=n.content_registry_id AND x.active)
			AND NOT EXISTS(SELECT 1 FROM public.privacy_holds h WHERE h.target_kind='whisper_nickname' AND h.target_id=n.content_registry_id AND h.status='active'))`, actor, *row.NicknameVersion).Scan(&valid).Error; err != nil {
			return err
		}
		if !valid {
			return command.ErrNotFound
		}
	}
	return nil
}

func (s *Service) privateBoxCard(ctx context.Context, db *gorm.DB, id, actor string, now time.Time) (boxMap, error) {
	if command.TaskBoxPrivatePaused(ctx) {
		return nil, command.ErrUnavailable
	}
	if !TaskBoxReadV2(ctx) {
		return nil, command.ErrClientUpgradeRequired
	}
	var row boxRow
	if err := db.Where("id=? AND author_id=? AND type='task' AND sealed_preview_version=1", id, actor).Take(&row).Error; err != nil {
		return nil, boxError(err)
	}
	a, err := s.readBoxWish(ctx, db, row.WishID, actor, now)
	if err != nil {
		return nil, err
	}
	if err = checkPrivateCard(ctx, db, a, row, actor, now); err != nil {
		return nil, err
	}
	labels, err := s.boxLabels(ctx, db, []boxRow{row}, now)
	if err != nil {
		return nil, err
	}
	p, err := s.boxDecode(ctx, row)
	if err != nil {
		return nil, err
	}
	actions := []string{}
	if !boxLive(row, now) {
		actions = append(actions, "withdraw")
	}
	if TaskBoxPhase(*a.event, now) == "collecting" && !command.TaskBoxWritesPaused(ctx, "private_edit") && p.Identity != nil &&
		(p.Identity.Mode != "semi" || labels.valid(actor, p.Identity)) {
		actions = append(actions, "edit")
	}
	return boxMap{"id": row.ID, "wish_id": row.WishID, "kind": row.Kind, "body": p.Body, "label": labels.label(row, p),
		"revision": row.Revision, "allowed_actions": actions, "event": viewEvent(*a.event, now)}, nil
}

// privateEditReceipt 使用独立命名空间，避免与投递确认键混淆。
func (s *Service) privateEditReceipt(row boxRow, key string) string {
	return s.commentDigest([]string{"private_edit", row.AuthorID, row.ID, key})
}

// resolvePrivateEdit 在作者和目标锁内只核实原键。尚未受理就封闭该键，防止迟到请求覆盖新稿。
func (s *Service) resolvePrivateEdit(db *gorm.DB, actor string, row boxRow, key string, now time.Time) (string, error) {
	if !newCard(row) || row.AuthorID != actor {
		return "", command.ErrNotFound
	}
	digest := sha256.Sum256([]byte(key))
	var accepted int64
	err := db.Model(&entity.CommandReceipt{}).Where("actor_kind='student' AND actor_id=? AND command_kind=? AND key_hash=? AND result_ref=?",
		actor, "PUT /api/v1/me/task-box-tasks/"+row.ID, digest[:], row.ID).Count(&accepted).Error
	if err != nil {
		return "", err
	}
	if accepted > 0 {
		return row.ID, nil
	}
	hash := s.privateEditReceipt(row, key)
	var prior boxRow
	err = db.Select("id").Where("author_id=? AND wish_id=? AND receipt=?", actor, row.WishID, hash).Take(&prior).Error
	if err == nil {
		return prior.ID, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", err
	}
	seal := boxRow{ID: uuid.NewString(), AuthorID: actor, WishID: row.WishID, Type: "seal", Status: "not_accepted", Receipt: &hash, CreatedAt: now, Version: 1, Revision: row.Revision}
	return seal.ID, db.Create(&seal).Error
}

// editPrivateCard 申请锁后复核时刻、代次和筛查状态，不沿用旧版批准或发布时间。
func (s *Service) editPrivateCard(ctx context.Context, tx *command.Tx, r BoxRequest, in BoxInput, a aggregate, row boxRow, event boxEvent, now time.Time) (string, error) {
	db := tx.DB()
	if err := checkPrivateCard(ctx, db, a, row, tx.Actor().ID, now); err != nil {
		return "", err
	}
	if !boxText(in.Body, 500) || in.ExpectedRevision < 1 || in.EventVersion < 1 {
		return "", command.ErrInvalid
	}
	if in.ExpectedRevision != row.Revision || in.EventVersion != event.Version || TaskBoxPhase(event, now) != "collecting" {
		return "", command.ErrVersionConflict
	}
	var sealed int64
	if err := db.Model(&boxRow{}).Where("author_id=? AND wish_id=? AND receipt=?", row.AuthorID, row.WishID, s.privateEditReceipt(row, r.Key)).Count(&sealed).Error; err != nil {
		return "", err
	}
	if sealed > 0 {
		return "", command.ErrConflict
	}
	if _, err := publishingpolicy.AdmitStudent(ctx, tx, publishingpolicy.Comment); err != nil {
		return "", err
	}
	p, err := s.boxDecode(ctx, row)
	if err != nil {
		return "", err
	}
	if p.Identity == nil || p.IdentityVersion != 1 {
		return "", command.ErrVersionConflict
	}
	if p.Identity.Mode == "semi" {
		labels, err := s.boxLabels(ctx, db, []boxRow{row}, now)
		if err != nil {
			return "", err
		}
		if !labels.valid(row.AuthorID, p.Identity) {
			return "", command.ErrCommentProfileConflict
		}
		p.Label = labels.label(row, p)
	}
	p.Body = in.Body
	if err := s.checkBoxText(ctx, tx, &p); err != nil {
		return "", err
	}
	payload, err := s.encryptCommentField(ctx, "task_box_task", row.ID, row.Revision+1, p)
	if err != nil {
		return "", err
	}
	changed := db.Model(&row).Where("version=? AND revision=? AND screening=?", row.Version, row.Revision, row.Screening).
		Updates(boxMap{
			"revision": row.Revision + 1, "version": row.Version + 1, "status": "pending",
			"screening": "queued", "visible_from": nil, "payload": payload,
			"screen_attempts": 0, "screen_next_at": nil, "screen_attention": false,
		})
	if changed.Error != nil {
		return "", changed.Error
	}
	if changed.RowsAffected != 1 {
		return "", command.ErrVersionConflict
	}
	return row.ID, nil
}
