package guide

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// AdminComment 是审核和治理的独立评论视图。
type AdminComment struct {
	ID          string    `json:"id"`
	GuideID     string    `json:"guide_id"`
	GuideTitle  string    `json:"guide_title"`
	RootID      *string   `json:"root_id,omitempty"`
	Body        string    `json:"body"`
	Author      Author    `json:"author"`
	SubmittedAt time.Time `json:"submitted_at"`
	Version     int64     `json:"version"`
	Status      string    `json:"status"`
	Hidden      bool      `json:"hidden"`
}

// CommentDecision 以待审核的具体任务版本进行裁决。
type CommentDecision struct {
	Decision        string `json:"decision"`
	Reason          string `json:"reason"`
	ExpectedVersion int64  `json:"expected_version"`
}

// CommentVisibilityInput 以最新版本更新一条已公开评论的运营状态。
type CommentVisibilityInput struct {
	Hidden          *bool  `json:"hidden"`
	Reason          string `json:"reason"`
	ExpectedVersion int64  `json:"expected_version"`
}

func knownCommentStatus(status string) bool {
	switch status {
	case "all", "pending", "approved", "rejected", "withdrawn", "closed":
		return true
	default:
		return false
	}
}

type adminCommentRow struct {
	entity.CommunityGuideComment
	GuideTitle string
	Nickname   string
}

func adminComments(db *gorm.DB) *gorm.DB {
	return db.Table("public.community_guide_comments AS c").
		Joins("JOIN public.community_guides g ON g.id=c.guide_id AND g.status<>'deleted'").
		Joins("JOIN public.community_guide_attempts p ON p.id=g.public_attempt AND p.guide_id=g.id AND p.status='approved'").
		Joins("JOIN public.accounts author ON author.id=c.author_id AND author.lifecycle='active'").
		Joins("JOIN public.accounts guide_owner ON guide_owner.id=g.owner_id AND guide_owner.lifecycle='active'").
		Select("c.*, p.title AS guide_title, author.nickname")
}

func adminCommentProjection(row adminCommentRow) AdminComment {
	return AdminComment{
		ID: row.ID, GuideID: row.GuideID, GuideTitle: row.GuideTitle, RootID: row.RootID, Body: row.Body,
		Author: Author{Label: row.Nickname}, SubmittedAt: row.SubmittedAt, Version: row.Version,
		Status: row.Status, Hidden: row.Hidden,
	}
}

func adminComment(db *gorm.DB, id string) (AdminComment, error) {
	var row adminCommentRow
	err := adminComments(db).Where("c.id=?", id).Take(&row).Error
	return adminCommentProjection(row), missing(err)
}

// ListAdminComments 分开审核队列和已公开发言治理列表。
func (s *Service) ListAdminComments(ctx context.Context, token, mode, status, value string, limit int) (out Page[AdminComment], err error) {
	if (mode != "review" && mode != "governance") || limit < 1 || limit > 50 {
		return out, command.ErrInvalid
	}
	if status == "" {
		status = "pending"
	}
	if !knownCommentStatus(status) {
		return out, command.ErrInvalid
	}
	err = s.adminRead(ctx, token, mode, "", func(db *gorm.DB, actor command.Actor) error {
		query := adminComments(db)
		if mode == "governance" {
			query = query.Where("c.status='approved' AND c.published_at IS NOT NULL")
		} else if status != "all" {
			query = query.Where("c.status=?", status)
		}
		scope := "comment/admin/" + mode + "/" + status + "/" + actor.ID
		if value != "" {
			point, err := s.decodeCursor(value, scope)
			if err != nil {
				return err
			}
			query = query.Where("(c.submitted_at,c.id)<(?,?::uuid)", point.At, point.ID)
		}
		var rows []adminCommentRow
		if err := query.Order("c.submitted_at DESC,c.id DESC").Limit(limit + 1).Scan(&rows).Error; err != nil {
			return err
		}
		if len(rows) > limit {
			rows = rows[:limit]
			last := rows[limit-1]
			out.NextCursor = s.encodeCursor(cursor{Scope: scope, At: last.SubmittedAt, ID: last.ID})
		}
		out.Items = make([]AdminComment, 0, len(rows))
		for _, row := range rows {
			out.Items = append(out.Items, adminCommentProjection(row))
		}
		return nil
	})
	return
}

func lockModeratedComment(tx *command.Tx, id string) (entity.CommunityGuideComment, error) {
	row, err := commentRow(tx.DB(), "", id, false)
	if err != nil {
		return row, err
	}
	// 先锁攻略，再锁评论。点赞、收藏和推荐也通过同一攻略串行业务状态变化。
	if _, err := guideRow(tx.DB(), row.GuideID, "", false, true); err != nil {
		return row, err
	}
	if _, _, err := authorProjection(tx.DB(), commentAccount(row)); err != nil {
		return row, err
	}
	return commentRow(tx.DB(), row.GuideID, id, true)
}

// DecideComment 审核该评论自身的受理稿，不受攻略后来切换公开版本的影响。
func (s *Service) DecideComment(ctx context.Context, token, key, rid, id string, in CommentDecision) (out AdminComment, err error) {
	in.Reason = strings.TrimSpace(in.Reason)
	if !validID(id) || in.ExpectedVersion < 1 || utf8.RuneCountInString(in.Reason) > 500 ||
		(in.Decision != "approve" && in.Decision != "reject") ||
		(in.Decision == "reject" && !validText(in.Reason)) {
		return out, command.ErrInvalid
	}
	err = s.execute(ctx, mutation{
		token: token, key: key, rid: rid, method: http.MethodPost, path: "/admin/guide-comment-reviews/" + id + "/decision",
		kind: "comment.review", adminAccess: "review", request: in,
		apply: func(tx *command.Tx) (string, error) {
			row, err := lockModeratedComment(tx, id)
			if err != nil {
				return "", err
			}
			if row.Version != in.ExpectedVersion || row.Status != "pending" {
				return "", command.ErrVersionConflict
			}
			status := "rejected"
			updates := map[string]any{"reason": in.Reason, "decided_by": tx.Actor().ID, "version": row.Version + 1}
			if in.Decision == "approve" {
				if _, err := guideRow(tx.DB(), row.GuideID, "", true, false); err != nil {
					return "", err
				}
				if row.RootID != nil {
					if err := requireReplyRoot(tx.DB(), row.GuideID, *row.RootID); err != nil {
						return "", err
					}
					if row.ReplyToCommentID == nil {
						return "", command.ErrNotFound
					}
					var target entity.CommunityGuideComment
					if err := visibleCommentQuery(tx.DB(), row.GuideID).Where("c.id=? AND COALESCE(c.root_id,c.id)=?", *row.ReplyToCommentID, *row.RootID).Take(&target).Error; err != nil {
						return "", missing(err)
					}
				}
				status = "approved"
				updates["published_at"] = tx.Now()
			}
			updates["status"] = status
			if err := tx.DB().Model(&entity.CommunityGuideComment{}).Where("id=?", id).Updates(updates).Error; err != nil {
				return "", err
			}
			if err := guideAudit(tx, "comment.review", id, in.Reason, row.Status, status); err != nil {
				return "", err
			}
			if status == "rejected" {
				// 攻略评论不可改稿，故原始内容版本恒为一。
				err = contentquery.NotifyRejectedComment(tx.DB(), "guide", commentAccount(row), row.ID, 1)
			}
			if status == "approved" {
				_, err = s.Metrics(ctx, tx.DB(), row.GuideID, "")
			}
			return id, err
		},
		resolve: func(tx *command.Tx, ref string) error {
			var err error
			out, err = adminComment(tx.DB(), ref)
			return err
		},
	})
	return
}

// SetCommentVisibility 隐藏或恢复已公开评论。恢复仍沿用最初的公开时刻。
func (s *Service) SetCommentVisibility(ctx context.Context, token, key, rid, id string, in CommentVisibilityInput) (out AdminComment, err error) {
	in.Reason = strings.TrimSpace(in.Reason)
	if !validID(id) || in.Hidden == nil || in.ExpectedVersion < 1 || !validText(in.Reason) ||
		utf8.RuneCountInString(in.Reason) > 500 {
		return out, command.ErrInvalid
	}
	err = s.execute(ctx, mutation{
		token: token, key: key, rid: rid, method: http.MethodPut, path: "/admin/guide-comment-governance/" + id + "/visibility",
		kind: "comment.visibility", adminAccess: "governance", request: in,
		apply: func(tx *command.Tx) (string, error) {
			row, err := lockModeratedComment(tx, id)
			if err != nil {
				return "", err
			}
			if row.Version != in.ExpectedVersion || row.Status != "approved" || row.PublishedAt == nil {
				return "", command.ErrVersionConflict
			}
			if row.Hidden == *in.Hidden {
				return id, nil
			}
			guide, err := guideRow(tx.DB(), row.GuideID, "", false, false)
			if err != nil {
				return "", err
			}
			published, err := governancePublishedAttempt(tx.DB(), guide)
			if err != nil {
				return "", err
			}
			before := visibilityAuditState{
				Hidden: row.Hidden, Version: row.Version, PublicAttempt: published.ID,
				PublicRevision: published.Revision, GuideID: row.GuideID, RootID: row.RootID,
			}
			after := before
			after.Hidden, after.Version = *in.Hidden, row.Version+1
			updates := map[string]any{"hidden": *in.Hidden, "version": row.Version + 1}
			if err := tx.DB().Model(&entity.CommunityGuideComment{}).Where("id=?", id).Updates(updates).Error; err != nil {
				return "", err
			}
			if err := guideAudit(tx, "comment.visibility", id, in.Reason, before, after); err != nil {
				return "", err
			}
			_, err = s.Metrics(ctx, tx.DB(), row.GuideID, "")
			return id, err
		},
		resolve: func(tx *command.Tx, ref string) error {
			var err error
			out, err = adminComment(tx.DB(), ref)
			return err
		},
	})
	return
}
