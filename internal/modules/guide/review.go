package guide

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// 后台会话验证会锁定帐号及会话，因此读取使用可写的一致快照。
var adminReadSnapshot = &sql.TxOptions{Isolation: sql.LevelRepeatableRead}

// ReviewSummary 为审核岗列出当前任务及该次稿件标题。
type ReviewSummary struct {
	ID          string    `json:"id"`
	GuideID     string    `json:"guide_id"`
	Version     int64     `json:"version"`
	Status      string    `json:"status"`
	Automatic   bool      `json:"automatic,omitempty"`
	SubmittedAt time.Time `json:"submitted_at"`
	Title       string    `json:"title"`
	Author      Author    `json:"author"`
}

// ReviewSnapshot 是一次审核尝试冻结的内容，图片地址按读取权限生成。
type ReviewSnapshot struct {
	AttemptID  string      `json:"attempt_id,omitempty"`
	Revision   int64       `json:"revision"`
	Title      string      `json:"title"`
	Body       *string     `json:"body,omitempty"`
	Category   string      `json:"category"`
	BodyBlocks []BodyBlock `json:"body_blocks"`
	ImageIDs   []string    `json:"image_ids"`
	Images     []Image     `json:"images"`
}

// ReviewDetail 并排展示送审快照与当前公开版。
type ReviewDetail struct {
	ReviewSummary
	Submission      ReviewSnapshot  `json:"submission"`
	Public          *ReviewSnapshot `json:"public"`
	RejectionReason string          `json:"rejection_reason,omitempty"`
}

// ReviewDecision 绑定本次审核任务的版本。
type ReviewDecision struct {
	Decision        string `json:"decision"`
	Reason          string `json:"reason"`
	ExpectedVersion int64  `json:"expected_version"`
}

func reviewProjection(db *gorm.DB, attempt entity.CommunityGuideAttempt, owner string) (out ReviewSummary, err error) {
	out = ReviewSummary{
		ID: attempt.ID, GuideID: attempt.GuideID, Version: attempt.Version, Status: attempt.Status,
		Automatic: automaticallyApproved(attempt), SubmittedAt: attempt.SubmittedAt.UTC(), Title: attempt.Title,
	}
	out.Author, _, err = authorProjection(db, owner)
	return
}

func automaticallyApproved(attempt entity.CommunityGuideAttempt) bool {
	return attempt.Status == "approved" && attempt.DecidedAt != nil && attempt.DecidedBy == nil
}

func publishAttempt(row *entity.CommunityGuide, id string, now time.Time) {
	row.Status, row.PublicAttempt = "published", &id
	if row.FirstPublishedAt == nil {
		row.FirstPublishedAt = &now
	}
}

func snapshotProjection(db *gorm.DB, owner string, row entity.CommunityGuideAttempt, admin bool) (out ReviewSnapshot, err error) {
	doc, err := parseGuideBody(row.Body, row.ImageIDs)
	if err != nil {
		return out, err
	}
	available, err := guideImageAvailability(db, owner, row.ImageIDs, false)
	if err != nil {
		return out, err
	}
	out = ReviewSnapshot{
		Revision: row.Revision, Title: row.Title, Category: row.Category, BodyBlocks: doc.blocks, ImageIDs: row.ImageIDs,
	}
	scope := ""
	if admin {
		out.AttemptID, scope = row.ID, "?attempt_id="+row.ID
	} else {
		out.Body = &row.Body
	}
	out.Images = imageProjections(row.ImageIDs, available, scope)
	return out, nil
}

func reviewDetail(db *gorm.DB, id string, lock bool) (out ReviewDetail, err error) {
	item, err := attemptRow(db, id, false)
	if err != nil {
		return out, err
	}
	row, err := guideRow(db, item.GuideID, "", false, lock)
	if err != nil {
		return out, err
	}
	if lock {
		// 先锁攻略后重读任务，保证回放与当前公开版来自同一时点。
		item, err = attemptRow(db, id, false)
		if err != nil {
			return out, err
		}
	}
	out.ReviewSummary, err = reviewProjection(db, item, row.OwnerID)
	if err != nil {
		return out, err
	}
	out.Submission, err = snapshotProjection(db, row.OwnerID, item, true)
	if err != nil {
		return out, err
	}
	out.RejectionReason = item.Reason
	if row.PublicAttempt != nil {
		published, err := governancePublishedAttempt(db, row)
		if err != nil {
			return out, err
		}
		display, err := snapshotProjection(db, row.OwnerID, published, true)
		if err != nil {
			return out, err
		}
		out.Public = &display
	}
	return out, nil
}

// AdminReviews 查询已授权运营人员的攻略审核队列。
func (s *Service) AdminReviews(ctx context.Context, token, status, next string, limit int) (out Page[ReviewSummary], err error) {
	if status == "" {
		status = "pending"
	}
	if !slices.Contains([]string{"all", "pending", "approved", "rejected", "withdrawn", "closed"}, status) ||
		limit < 1 || limit > 50 {
		return out, command.ErrInvalid
	}
	err = s.adminRead(ctx, token, "review", "", func(db *gorm.DB, actor command.Actor) error {
		scope := "review:" + actor.ID + ":" + status
		q := db.Model(&entity.CommunityGuideAttempt{}).Select("community_guide_attempts.*").
			Joins("JOIN public.community_guides g ON g.id=community_guide_attempts.guide_id AND g.status<>'deleted'").
			Joins("JOIN public.accounts a ON a.id=g.owner_id AND a.lifecycle='active'")
		if status != "all" {
			q = q.Where("community_guide_attempts.status=?", status)
		}
		if next != "" {
			point, err := s.decodeCursor(next, scope)
			if err != nil {
				return err
			}
			q = applyCursor(q, point, "community_guide_attempts.submitted_at", "community_guide_attempts.id")
		}
		var rows []entity.CommunityGuideAttempt
		if err := q.Order("community_guide_attempts.submitted_at DESC,community_guide_attempts.id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) > limit {
			rows = rows[:limit]
			last := rows[len(rows)-1]
			out.NextCursor = s.encodeCursor(cursor{Scope: scope, At: last.SubmittedAt, ID: last.ID})
		}
		out.Items = make([]ReviewSummary, 0, len(rows))
		for _, attempt := range rows {
			row, err := guideRow(db, attempt.GuideID, "", false, false)
			if err != nil {
				return err
			}
			item, err := reviewProjection(db, attempt, row.OwnerID)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, item)
		}
		return nil
	}, adminReadSnapshot)
	return
}

// AdminReview 读取审核尝试，正文始终来自不可变快照。
func (s *Service) AdminReview(ctx context.Context, token, id string) (out ReviewDetail, err error) {
	err = s.adminRead(ctx, token, "review", "", func(db *gorm.DB, actor command.Actor) error {
		out, err = reviewDetail(db, id, false)
		if err != nil {
			return err
		}
		return db.Create(&entity.AccessAudit{
			ID: uuid.NewString(), ActorID: actor.ID, SubjectRef: id, Purpose: "guide_review_detail", Outcome: "allowed",
		}).Error
	}, adminReadSnapshot)
	return
}

// DecideReview 串行更新公开版本指针、审核结果和对应审计。
func (s *Service) DecideReview(ctx context.Context, token, key, rid, id string, input ReviewDecision) (out ReviewDetail, err error) {
	if !validID(id) || input.ExpectedVersion < 1 {
		return out, command.ErrInvalid
	}
	reason := strings.TrimSpace(input.Reason)
	if input.Decision != "approve" && (input.Decision != "reject" || !validText(reason)) {
		return out, command.ErrInvalid
	}
	d := mutation{
		token: token, key: key, rid: rid, method: "POST", path: "/admin/guide-reviews/" + id + "/decision", kind: "review.decide",
		adminAccess: "review", request: input,
	}
	d.apply = func(tx *command.Tx) (string, error) {
		db := tx.DB()
		attempt, err := attemptRow(db, id, false)
		if err != nil {
			return "", err
		}
		row, err := guideRow(db, attempt.GuideID, "", false, true)
		if err != nil {
			return "", err
		}
		attempt, err = attemptRow(db, id, true)
		if err != nil {
			return "", err
		}
		if attempt.Version != input.ExpectedVersion || attempt.Status != "pending" || row.ActiveAttempt == nil ||
			*row.ActiveAttempt != id || row.Status != "pending" {
			return "", command.ErrVersionConflict
		}
		decision := "rejected"
		row.Status = "rejected"
		now := tx.Now()
		if input.Decision == "approve" {
			if _, err := reviewableGuideDocument(db, row.OwnerID, attempt.Title, attempt.Body, attempt.Category, attempt.ImageIDs); err != nil {
				return "", err
			}
			decision, reason = "approved", ""
			publishAttempt(&row, attempt.ID, now)
		}
		if err := db.Model(&entity.CommunityGuideAttempt{}).Where("id=?", id).Updates(map[string]any{
			"status": decision, "reason": reason, "version": attempt.Version + 1, "decided_at": now, "decided_by": tx.Actor().ID,
		}).Error; err != nil {
			return "", err
		}
		row.Version++
		row.UpdatedAt = now
		if err := saveGuide(db, row); err != nil {
			return "", err
		}
		return id, guideAudit(tx, "review", id, reason, attempt.Status, decision)
	}
	d.resolve = func(tx *command.Tx, ref string) error {
		out, err = reviewDetail(tx.DB(), ref, true)
		return err
	}
	err = s.execute(ctx, d)
	return
}

// GovernanceItem 为治理岗位显示当前已审版本的标题和状态。
type GovernanceItem struct {
	ID               string     `json:"id"`
	Title            string     `json:"title"`
	Version          int64      `json:"version"`
	Hidden           bool       `json:"hidden"`
	FirstPublishedAt *time.Time `json:"first_published_at,omitempty"`
}

// GovernanceDetail 补充治理人员可核查的当前已审版本。
type GovernanceDetail struct {
	GovernanceItem
	PublicRevision int64             `json:"public_revision"`
	Category       string            `json:"category"`
	BodyBlocks     []BodyBlock       `json:"body_blocks"`
	ImageIDs       []string          `json:"image_ids"`
	Images         []GovernanceImage `json:"images"`
}

// GovernanceImage 指向需要治理权限的图片规格。
type GovernanceImage struct {
	ID          string `json:"id"`
	Position    int    `json:"position"`
	PreviewURL  string `json:"preview_url"`
	OriginalURL string `json:"original_url"`
}

// VisibilityInput 只修改运营可见性。
type VisibilityInput struct {
	Hidden          *bool  `json:"hidden"`
	ExpectedVersion int64  `json:"expected_version"`
	Reason          string `json:"reason"`
}

// visibilityAuditState 记录处置时的已审快照，供后续改稿后定位。
type visibilityAuditState struct {
	Hidden         bool    `json:"hidden"`
	Version        int64   `json:"version"`
	PublicAttempt  string  `json:"public_attempt"`
	PublicRevision int64   `json:"public_revision"`
	GuideID        string  `json:"guide_id,omitempty"`
	RootID         *string `json:"root_id,omitempty"`
}

func governanceItem(db *gorm.DB, row entity.CommunityGuide) (out GovernanceItem, err error) {
	current, err := governancePublishedAttempt(db, row)
	if err == nil {
		out = GovernanceItem{ID: row.ID, Title: current.Title, Version: row.Version, Hidden: row.Hidden, FirstPublishedAt: row.FirstPublishedAt}
	}
	return
}

func governancePublishedAttempt(db *gorm.DB, row entity.CommunityGuide) (entity.CommunityGuideAttempt, error) {
	if row.PublicAttempt == nil {
		return entity.CommunityGuideAttempt{}, command.ErrNotFound
	}
	current, err := attemptRow(db, *row.PublicAttempt, false)
	if err == nil && (current.GuideID != row.ID || current.Status != "approved") {
		err = command.ErrNotFound
	}
	return current, err
}

// ReadGovernance 返回已审快照，即使攻略已因治理下架。
func (s *Service) ReadGovernance(ctx context.Context, token, id string) (out GovernanceDetail, err error) {
	err = s.adminRead(ctx, token, "governance", "", func(db *gorm.DB, _ command.Actor) error {
		row, err := guideRow(db, id, "", false, false)
		if err != nil {
			return err
		}
		attempt, err := governancePublishedAttempt(db, row)
		if err != nil {
			return err
		}
		doc, err := parseGuideBody(attempt.Body, attempt.ImageIDs)
		if err != nil {
			return err
		}
		images, err := governanceImages(db, row, attempt.ImageIDs)
		if err != nil {
			return err
		}
		out = GovernanceDetail{
			GovernanceItem: GovernanceItem{ID: row.ID, Title: attempt.Title, Version: row.Version, Hidden: row.Hidden, FirstPublishedAt: row.FirstPublishedAt},
			PublicRevision: attempt.Revision, Category: attempt.Category, BodyBlocks: doc.blocks, ImageIDs: attempt.ImageIDs, Images: images,
		}
		return nil
	}, adminReadSnapshot)
	return
}

func governanceImages(db *gorm.DB, row entity.CommunityGuide, ordered []string) ([]GovernanceImage, error) {
	out := make([]GovernanceImage, 0, len(ordered))
	if len(ordered) == 0 {
		return out, nil
	}
	var ready []string
	err := db.Model(&entity.CommunityGuideImage{}).
		Where("id IN ? AND owner_id = ? AND status = 'ready'", ordered, row.OwnerID).
		Where("octet_length(preview)>0 AND octet_length(original)>0").
		Pluck("id", &ready).Error
	if err != nil {
		return nil, err
	}
	for index, id := range ordered {
		if slices.Contains(ready, id) {
			root := "/api/v1/admin/guide-governance/" + row.ID + "/images/" + id + "/"
			out = append(out, GovernanceImage{ID: id, Position: index, PreviewURL: root + "preview", OriginalURL: root + "original"})
		}
	}
	return out, nil
}

// Governance 列出曾公开且当前仍可处置的攻略。
func (s *Service) Governance(ctx context.Context, token, visibility, next string, limit int) (out Page[GovernanceItem], err error) {
	if !slices.Contains([]string{"", "all", "hidden", "listed", "visible"}, visibility) || limit < 1 || limit > 50 {
		return out, command.ErrInvalid
	}
	err = s.adminRead(ctx, token, "governance", "", func(db *gorm.DB, actor command.Actor) error {
		scope := "governance:" + actor.ID + ":" + visibility
		q := liveGuides(db).Where("public_attempt IS NOT NULL")
		switch visibility {
		case "hidden":
			q = q.Where("hidden")
		case "listed", "visible":
			q = q.Where("NOT hidden")
		}
		if next != "" {
			point, err := s.decodeCursor(next, scope)
			if err != nil {
				return err
			}
			q = applyCursor(q, point, "first_published_at", "id")
		}
		var rows []entity.CommunityGuide
		if err := q.Order("first_published_at DESC,id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) > limit {
			rows = rows[:limit]
			last := rows[len(rows)-1]
			out.NextCursor = s.encodeCursor(cursor{Scope: scope, At: *last.FirstPublishedAt, ID: last.ID})
		}
		out.Items = make([]GovernanceItem, 0, len(rows))
		for _, row := range rows {
			item, err := governanceItem(db, row)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, item)
		}
		return nil
	}, adminReadSnapshot)
	return
}

// SetVisibility 下架或恢复当前已审攻略，遵循现有治理岗位。
func (s *Service) SetVisibility(ctx context.Context, token, key, rid, id string, in VisibilityInput) (out GovernanceItem, err error) {
	reason := strings.TrimSpace(in.Reason)
	if !validID(id) || in.Hidden == nil || in.ExpectedVersion < 1 || !validText(reason) {
		return out, command.ErrInvalid
	}
	d := mutation{token: token, key: key, rid: rid, method: "PUT", path: "/admin/guide-governance/" + id + "/visibility",
		kind: "governance.visibility", adminAccess: "governance", request: in}
	d.apply = func(tx *command.Tx) (string, error) {
		row, err := guideRow(tx.DB(), id, "", false, true)
		if err != nil {
			return "", err
		}
		published, err := governancePublishedAttempt(tx.DB(), row)
		if err != nil {
			return "", err
		}
		if row.Version != in.ExpectedVersion {
			return "", command.ErrVersionConflict
		}
		if row.Hidden == *in.Hidden {
			return id, nil
		}
		before := visibilityAuditState{
			Hidden: row.Hidden, Version: row.Version, PublicAttempt: published.ID, PublicRevision: published.Revision,
		}
		row.Hidden, row.Version = *in.Hidden, row.Version+1
		if err := saveGuide(tx.DB(), row); err != nil {
			return "", err
		}
		after := before
		after.Hidden, after.Version = row.Hidden, row.Version
		return id, guideAudit(tx, "governance.visibility", id, reason, before, after)
	}
	d.resolve = func(tx *command.Tx, ref string) error {
		row, err := guideRow(tx.DB(), ref, "", false, false)
		if err != nil {
			return err
		}
		out, err = governanceItem(tx.DB(), row)
		return err
	}
	err = s.execute(ctx, d)
	return
}
