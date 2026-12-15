package guide

import (
	"context"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/publishingpolicy"
)

// CommentInput 是攻略正文下的评论或对一个仍可见评论的回复。
type CommentInput struct {
	Body             string  `json:"body"`
	ReplyToCommentID *string `json:"reply_to_comment_id,omitempty"`
}

// CommentReceipt 提供稳定评论标识和所属根楼，供本人核对受理。
type CommentReceipt struct {
	ID     string  `json:"id"`
	Status string  `json:"status"`
	RootID *string `json:"root_id,omitempty"`
}

func commentRow(db *gorm.DB, guideID, id string, lock bool) (row entity.CommunityGuideComment, err error) {
	if !validID(id) {
		return row, command.ErrNotFound
	}
	query := db.Where("id=?", id)
	if guideID != "" {
		query = query.Where("guide_id=?", guideID)
	}
	if lock {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err = missing(query.Take(&row).Error)
	return
}

func commentReceipt(row entity.CommunityGuideComment) CommentReceipt {
	return CommentReceipt{ID: row.ID, Status: row.Status, RootID: row.RootID}
}

// CreateComment 以当前评论策略接收稿件，待审时仅回报受理标识。
func (s *Service) CreateComment(ctx context.Context, token, key, rid, guideID string, in CommentInput) (out CommentReceipt, err error) {
	in.Body = strings.TrimSpace(in.Body)
	if !validID(guideID) || !validText(in.Body) || utf8.RuneCountInString(in.Body) > 500 ||
		(in.ReplyToCommentID != nil && !validID(*in.ReplyToCommentID)) {
		return out, command.ErrInvalid
	}
	err = s.execute(ctx, mutation{
		token: token, key: key, rid: rid, method: http.MethodPost, path: "/guides/" + guideID + "/comments",
		kind: "comment.create", request: in,
		authorize: func(tx *command.Tx) error {
			_, err := guideRow(tx.DB(), guideID, "", true, true)
			return err
		},
		apply: func(tx *command.Tx) (string, error) {
			policyVersion, err := publishingpolicy.AdmitStudent(ctx, tx, publishingpolicy.Comment)
			if err != nil {
				return "", err
			}
			actor := tx.Actor().ID
			row := entity.CommunityGuideComment{
				CommentExperience: command.CommentExperience(ctx),
				ID:                uuid.NewString(), GuideID: guideID, AuthorID: &actor, Body: in.Body,
				Status: "pending", Version: 1, SubmittedAt: tx.Now(), PolicyVersion: policyVersion,
				ReplyToCommentID: in.ReplyToCommentID,
			}
			if row.ReplyToCommentID != nil {
				var target entity.CommunityGuideComment
				err = visibleCommentQuery(tx.DB(), guideID).Where("c.id=?", *row.ReplyToCommentID).Take(&target).Error
				if err != nil {
					return "", missing(err)
				}
				if target.RootID != nil {
					if err := requireReplyRoot(tx.DB(), guideID, *target.RootID); err != nil {
						return "", err
					}
				}
				row.RootID = target.RootID
				if row.RootID == nil {
					row.RootID = &target.ID
				}
			}
			if _, err := s.text.ForReview(ctx, tx, 2, in.Body); err != nil {
				return "", err
			}
			return row.ID, tx.DB().Create(&row).Error
		},
		resolve: func(tx *command.Tx, id string) error {
			row, err := commentRow(tx.DB(), guideID, id, false)
			if err != nil {
				return err
			}
			if commentAccount(row) != tx.Actor().ID {
				return command.ErrNotFound
			}
			out = commentReceipt(row)
			return nil
		},
	})
	return
}

// WithdrawComment 撤回本人的发言，保留仍公开的楼内回复。
func (s *Service) WithdrawComment(ctx context.Context, token, key, rid, guideID, id string) (out CommentReceipt, err error) {
	if !validID(guideID) || !validID(id) {
		return out, command.ErrInvalid
	}
	err = s.execute(ctx, mutation{
		token: token, key: key, rid: rid, method: http.MethodPost,
		path: "/guides/" + guideID + "/comments/" + id + "/withdraw", kind: "comment.withdraw",
		authorize: func(tx *command.Tx) error {
			_, err := guideRow(tx.DB(), guideID, "", false, true)
			if err != nil {
				return err
			}
			row, err := commentRow(tx.DB(), guideID, id, true)
			if err != nil {
				return err
			}
			if commentAccount(row) != tx.Actor().ID {
				return command.ErrNotFound
			}
			return nil
		},
		apply: func(tx *command.Tx) (string, error) {
			row, err := commentRow(tx.DB(), guideID, id, false)
			if err != nil {
				return "", err
			}
			switch row.Status {
			case "withdrawn":
				return id, nil
			case "pending", "approved":
			default:
				return "", command.ErrVersionConflict
			}
			updates := map[string]any{"status": "withdrawn", "version": row.Version + 1, "body": ""}
			if err := tx.DB().Model(&entity.CommunityGuideComment{}).Where("id=?", id).Updates(updates).Error; err != nil {
				return "", err
			}
			// 与审核、隐藏使用同一攻略锁，按修改后的实际公开记录重算。
			_, err = s.Metrics(ctx, tx.DB(), guideID, tx.Actor().ID)
			return id, err
		},
		resolve: func(tx *command.Tx, ref string) error {
			row, err := commentRow(tx.DB(), guideID, ref, false)
			if err == nil {
				out = commentReceipt(row)
			}
			return err
		},
	})
	return
}

// requireReplyRoot 撤回占位只保留已公开回复，不能再接受新回复。
func requireReplyRoot(db *gorm.DB, guideID, id string) error {
	var root entity.CommunityGuideComment
	return missing(visibleCommentQuery(db, guideID).Where("c.id=? AND c.root_id IS NULL", id).Take(&root).Error)
}
