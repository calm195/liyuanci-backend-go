package resourceplaza

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// CommentInput 是发表及本人撤回请求，对应端点只接收相关字段。
type CommentInput struct {
	Body          string `json:"body,omitempty"`
	PreviousID    string `json:"previous_comment_id,omitempty"`
	ExpectVersion int64  `json:"expected_version,omitempty"`
}

func validCommentText(text string, required bool) bool {
	runes := utf8.RuneCountInString(text)
	return (!required || runes > 0) && runes <= 500 && utf8.ValidString(text) &&
		!strings.ContainsFunc(text, func(r rune) bool {
			return unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\r'
		})
}

func (s *Service) commentCommand(db *gorm.DB, a actor, key, scope string, in any, apply func() (string, error)) (string, error) {
	return s.resourceCommand(db, a, key, scope, s.commentDigest(in), apply)
}

// resourceCommand 在授权事务中复用已提交的命令引用，或一次完成写入和回执。
func (s *Service) resourceCommand(db *gorm.DB, a actor, key, scope string, digest []byte, apply func() (string, error)) (string, error) {
	kind := "student"
	if a.Admin {
		kind = "admin"
	}
	prior, err := commentReplay(db, a, kind, key, scope, digest)
	if err != nil || prior != "" {
		return prior, err
	}
	ref, err := apply()
	if err != nil {
		return "", err
	}
	receipt := entity.CommandReceipt{
		ActorKind: kind, ActorID: a.ID, CommandKind: scope,
		KeyHash: writeKey(key), RequestHash: digest, ResultRef: ref,
		LifecycleBound: true, ExpiresAt: a.Now.Add(24 * time.Hour),
	}
	return ref, db.Create(&receipt).Error
}

func (s *Service) commentDigest(in any) []byte {
	mac := hmac.New(sha256.New, s.cfg.Key)
	_, _ = mac.Write([]byte("learning.comment.request.v1\x00"))
	raw, _ := json.Marshal(in)
	defer clear(raw)
	_, _ = mac.Write(raw)
	return mac.Sum(nil)
}

func commentReplay(db *gorm.DB, a actor, kind, key, scope string, digest []byte) (string, error) {
	var prior entity.CommandReceipt
	err := db.Where("actor_kind=? AND actor_id=? AND command_kind=? AND key_hash=?", kind, a.ID, scope, writeKey(key)).Take(&prior).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !bytes.Equal(prior.RequestHash, digest) {
		return "", command.ErrIdempotencyConflict
	}
	return prior.ResultRef, nil
}

func (s *Service) lockCommentOffering(db *gorm.DB, offering string) error {
	if e := lockLearningCatalog(db); e != nil {
		return e
	}
	_, e := s.visibleSubject(db, offering)
	return e
}

// SubmitComment 先核对会话及已提交命令，在事务外检测正文，再在写入事务中重验资格和目录。
func (s *Service) SubmitComment(ctx context.Context, token, rid, key, offering string, in CommentInput) (out any, err error) {
	defer s.done("learning.comment.submit", rid, time.Now(), &err)
	in.Body = strings.TrimSpace(in.Body)
	if !validApplicationKey(key) || !validCommentText(in.Body, true) || in.ExpectVersion != 0 {
		return nil, command.ErrInvalid
	}
	if in.PreviousID != "" {
		if in.PreviousID, err = ID(in.PreviousID); err != nil {
			return nil, err
		}
	}
	scope := s.commentScope("submit.") + offering
	var author string
	err = s.transaction(ctx, token, false, false, func(db *gorm.DB, a actor) error {
		if a.Muted {
			return command.ErrForbidden
		}
		if _, e := s.visibleSubject(db, offering); e != nil {
			return e
		}
		author = a.ID
		prior, e := commentReplay(db, a, "student", key, scope, s.commentDigest(in))
		if e != nil {
			return e
		}
		if prior != "" {
			out, e = s.ownCommentResult(db, a, prior)
		}
		return e
	})
	if err != nil || out != nil {
		return out, err
	}
	if s.cfg.CheckCommentText == nil {
		return nil, command.ErrUnavailable
	}
	check := s.cfg.CheckCommentText(ctx, s.db.WithContext(ctx), author, in.Body)
	manual := errors.Is(check, command.ErrContentReview)
	if errors.Is(check, command.ErrReviewPending) {
		return nil, command.ErrContentViolation
	}
	if check != nil && !manual {
		return nil, normalizeError(check)
	}
	err = s.transaction(ctx, token, false, true, func(db *gorm.DB, a actor) error {
		if a.ID != author {
			return command.ErrForbidden
		}
		if e := s.lockCommentOffering(db, offering); e != nil {
			return e
		}
		ref, e := s.commentCommand(db, a, key, scope, in, func() (string, error) {
			return s.createComment(db, a, offering, in, manual)
		})
		if e != nil {
			return e
		}
		out, e = s.ownCommentResult(db, a, ref)
		return e
	})
	return out, err
}

func (s *Service) createComment(db *gorm.DB, a actor, offering string, in CommentInput, review bool) (string, error) {
	exists, err := hasRows(db, "SELECT 1 FROM "+s.commentTable()+" WHERE "+s.subjectColumn()+"=? AND author_id=? AND status IN ('pending','published')", offering, a.ID)
	if err != nil {
		return "", err
	}
	if exists {
		return "", command.ErrConflict
	}
	if in.PreviousID != "" {
		previous, e := s.findComment(db, in.PreviousID, false)
		if e != nil {
			return "", e
		}
		if previous.subjectID() != offering || previous.AuthorID != a.ID || previous.Status != "rejected" {
			return "", command.ErrNotFound
		}
	}
	if s.cfg.CheckLearningRules != nil {
		if err = s.cfg.CheckLearningRules(db.Statement.Context, db, in.Body); err != nil {
			if errors.Is(err, command.ErrReviewPending) {
				return "", command.ErrContentViolation
			}
			return "", err
		}
	}
	row := commentRecord{LearningOfferingComment: entity.LearningOfferingComment{
		ID: uuid.NewString(), OfferingID: offering, AuthorID: a.ID,
		PreviousCommentID: optionalBinding(in.PreviousID), Status: "pending", Version: 1, CreatedAt: a.Now,
	}}
	registryStatus := "human_required"
	if !review {
		row.Status, row.PublishedAt, registryStatus = "published", &a.Now, "approved"
	}
	row.BodyCipher, err = s.encrypt(db.Statement.Context, s.bodyPurpose(), row.ID, 1, in.Body)
	if err != nil {
		return "", err
	}
	if s.courseComments {
		row.CourseID, row.OfferingID = offering, ""
	}
	if err = s.insertComment(db, &row); err != nil {
		return "", err
	}
	registry := entity.ContentRegistry{
		ID: row.ID, Kind: s.commentKind(), EntityID: row.ID,
		ContentVersion: 1, AuthorID: a.ID, Status: registryStatus,
		SchoolDetectionVersion: "learning_comment_policy", SchoolDetectionState: "pending",
	}
	return row.ID, db.Create(&registry).Error
}

func (s *Service) ownCommentResult(db *gorm.DB, a actor, ref string) (commentReceipt, error) {
	row, err := s.findComment(db, ref, false)
	if err != nil {
		return commentReceipt{}, err
	}
	if row.AuthorID != a.ID {
		return commentReceipt{}, command.ErrNotFound
	}
	return s.commentReceipt(db, row)
}

// WithdrawComment 允许禁言期间撤回本人正文，与人工审核及举报下架互斥。
func (s *Service) WithdrawComment(ctx context.Context, token, rid, key, id string, in CommentInput) (out any, err error) {
	defer s.done("learning.comment.withdraw", rid, time.Now(), &err)
	if !validApplicationKey(key) || in.ExpectVersion <= 0 || in.Body != "" || in.PreviousID != "" {
		return nil, command.ErrInvalid
	}
	err = s.transactionAccess(ctx, token, false, true, true, false, func(db *gorm.DB, a actor) error {
		row, e := s.findComment(db, id, false)
		if e != nil {
			return e
		}
		if row.AuthorID != a.ID {
			return command.ErrNotFound
		}
		if e = s.lockCommentOffering(db, row.subjectID()); e != nil {
			return e
		}
		row, e = s.findComment(db, id, true)
		if e != nil {
			return e
		}
		ref, e := s.commentCommand(db, a, key, s.commentScope("withdraw.")+id, in, func() (string, error) {
			if row.Version != in.ExpectVersion {
				return "", command.ErrVersionConflict
			}
			if row.Status != "pending" && row.Status != "published" {
				return "", command.ErrConflict
			}
			if e := s.moveOfferingComment(db, row, "withdrawn", "cancelled", "", a.Now); e != nil {
				return "", e
			}
			e := s.closeOfferingReports(db, row.ID, nil, "作者已撤回评论。")
			return row.ID, e
		})
		if e != nil {
			return e
		}
		out, e = s.ownCommentResult(db, a, ref)
		return e
	})
	return out, err
}

func (s *Service) moveOfferingComment(db *gorm.DB, row commentRecord, status, registryStatus, reason string, now time.Time) error {
	fields := map[string]any{"status": status, "reason": reason, "version": row.Version + 1}
	if status == "published" {
		fields["published_at"] = now
	}
	if e := s.commentRows(db).Where("id=?", row.ID).Updates(fields).Error; e != nil {
		return e
	}
	return db.Model(&entity.ContentRegistry{}).Where("id=? AND kind=?", row.ID, s.commentKind()).
		Update("status", registryStatus).Error
}

func (s *Service) closeOfferingReports(db *gorm.DB, comment string, handler *string, reason string) error {
	return db.Model(&entity.Report{}).
		Where("target_kind=? AND target_id=? AND status IN ('pending','processing')", s.commentKind(), comment).
		Updates(map[string]any{"status": "resolved", "handler_id": handler, "decision_reason": reason, "version": gorm.Expr("version+1")}).Error
}
