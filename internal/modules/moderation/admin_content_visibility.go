package moderation

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// VisibilityInput 携带仅针对运营可见性的期望状态与版本。
type VisibilityInput struct {
	Hidden           *bool  `json:"hidden"`
	ExpectedRevision *int64 `json:"expected_revision"`
	Reason           string `json:"reason"`
}

// VisibilityResult 是成功操作的最小回执。
type VisibilityResult struct {
	Hidden   bool   `json:"hidden"`
	Revision int64  `json:"visibility_revision"`
	Reason   string `json:"visibility_reason"`
}

// VisibilityAction 是授权后台详情中的运营操作记录。
type VisibilityAction struct {
	Revision int64     `json:"revision"`
	ActorID  string    `json:"actor_id"`
	Hidden   bool      `json:"hidden"`
	Reason   string    `json:"reason"`
	At       time.Time `json:"at"`
}

func (s *AdminContent) visibilityHistory(ctx context.Context, db *gorm.DB, id string) (out []VisibilityAction, err error) {
	kind, _, _, _ := s.visibilityTarget()
	err = db.WithContext(ctx).Model(&entity.ContentVisibilityAction{}).
		Select("revision, actor_id, hidden, reason, at").Where("target_kind=? AND target_id=?", kind, id).
		Order("revision DESC").Limit(adminContentPageSize).Find(&out).Error
	return
}

func (s *AdminContent) visibilityTarget() (string, command.ResourceKind, string, string) {
	if s.wishes != nil {
		return "wish", command.Wish, "public.wishes", "wishes"
	}
	return "whisper_post", command.WhisperPost, "public.whisper_posts", "whispers"
}

func (s *AdminContent) visibilityReason(ctx context.Context, db *gorm.DB, id string, revision int64) (reason string, err error) {
	if revision == 0 {
		return "", nil
	}
	kind, _, _, _ := s.visibilityTarget()
	err = db.WithContext(ctx).Model(&entity.ContentVisibilityAction{}).Where("target_kind=? AND target_id=? AND revision=?", kind, id, revision).Select("reason").Scan(&reason).Error
	return
}

// SetVisibility 取得与互动、内容审核相同的账号和内容锁，再写入运营状态和审计。
func (s *AdminContent) SetVisibility(ctx context.Context, token, key, rid, id string, in VisibilityInput) (out VisibilityResult, err error) {
	defer s.review.done("admin_content."+s.kind()+".visibility", rid, time.Now(), &err)
	in.Reason = strings.TrimSpace(in.Reason)
	if !validID(id) || in.Hidden == nil || in.ExpectedRevision == nil || *in.ExpectedRevision < 0 || !text(in.Reason, 500) {
		return out, command.ErrInvalid
	}
	kind, resource, table, endpoint := s.visibilityTarget()
	d := command.Definition{
		Kind:         "admin_content." + kind + ".visibility",
		Method:       "PUT",
		ResourcePath: "/api/v1/admin/content/" + endpoint + "/" + id + "/visibility",
		ActorKind:    "admin",
		AllowedRoles: []string{"super_admin", "review_operator"},
		Discover: func(ctx context.Context, db *gorm.DB, _ command.Subject) (command.Discovery, error) {
			var target struct{ OwnerID string }
			result := db.WithContext(ctx).Table(table).Where("id=?", id).Select("owner_id").Scan(&target)
			if result.Error != nil {
				return command.Discovery{}, result.Error
			}
			if result.RowsAffected != 1 {
				return command.Discovery{}, command.ErrNotFound
			}
			return command.Discovery{Accounts: []string{target.OwnerID}, Resources: []command.Resource{{Kind: resource, ID: id}}}, nil
		},
		Authorize: func(_ context.Context, tx *command.Tx) error {
			_, err := s.summary(tx.DB(), id, tx.Now())
			return err
		},
		Apply: func(ctx context.Context, tx *command.Tx) (string, error) {
			if s.review.cfg.PauseVisibility {
				return "", command.ErrModeUnavailable
			}
			db := tx.DB().WithContext(ctx)
			row, err := s.summary(db, id, tx.Now())
			if err != nil {
				return "", err
			}
			if row.VisibilityRevision != *in.ExpectedRevision {
				return "", command.ErrVersionConflict
			}
			// 只恢复仍为已发布的原盒。账号锁排除了同期建稿与恢复之间的竞态。
			if kind == "wish" && !*in.Hidden && row.Hidden {
				var w entity.Wish
				if err = db.Where("id=?", id).Take(&w).Error; err != nil {
					return "", err
				}
				if w.TaskBoxEventID != nil {
					if command.TaskBoxWritesPaused(ctx, "owner") {
						return "", command.ErrUnavailable
					}
					if w.State != "published" {
						return "", command.ErrConflict
					}
					var occupied bool
					if err = db.Raw("SELECT EXISTS(SELECT 1 FROM public.active_box_wishes WHERE event_id=? AND owner_id=? AND wish_id<>?)", *w.TaskBoxEventID, w.OwnerID, id).Scan(&occupied).Error; err != nil {
						return "", err
					}
					if occupied {
						return "", command.ErrTaskBoxAlreadyCreated
					}
				}
			}
			action := entity.ContentVisibilityAction{
				ID: uuid.NewString(), TargetKind: kind, TargetID: id, ActorID: tx.Actor().ID,
				PreviousHidden: row.Hidden, Hidden: *in.Hidden, Revision: row.VisibilityRevision + 1,
				Reason: in.Reason, RequestID: rid, At: tx.Now(),
			}
			if err = db.Table(table).Where("id=?", id).Updates(map[string]any{
				"operational_hidden": action.Hidden, "visibility_revision": action.Revision,
			}).Error; err != nil {
				return "", err
			}
			return action.ID, db.Create(&action).Error
		},
		Resolve: func(ctx context.Context, tx *command.Tx, ref string) error {
			var action entity.ContentVisibilityAction
			if err := tx.DB().WithContext(ctx).Where("id=? AND target_kind=? AND target_id=?", ref, kind, id).Take(&action).Error; err != nil {
				return err
			}
			out = VisibilityResult{Hidden: action.Hidden, Revision: action.Revision, Reason: action.Reason}
			return nil
		},
	}
	_, err = s.review.engine.Execute(ctx, d, command.Input{Token: token, IdempotencyKey: key, RequestID: rid, Request: in})
	return
}
