package guide

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/publishingpolicy"
)

// DraftInput 按编辑代次保存标题、正文、分类和有序配图。
type DraftInput struct {
	Title           string   `json:"title"`
	Body            string   `json:"body"`
	Category        string   `json:"category"`
	ImageIDs        []string `json:"image_ids"`
	ExpectedVersion int64    `json:"expected_version,omitempty"`
}

// VersionInput 指定命令所针对的当前版本。
type VersionInput struct {
	ExpectedVersion int64 `json:"expected_version"`
}

// DraftAttemptResult 记录本次命令所指的审核尝试及其结果。
type DraftAttemptResult struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	Automatic bool   `json:"automatic,omitempty"`
}

// Draft 为本人显示下一步操作、当前编辑稿及驳回信息。
type Draft struct {
	ID                 string                     `json:"id"`
	Title              string                     `json:"title"`
	Body               *string                    `json:"body,omitempty"`
	BodyBlocks         *[]BodyBlock               `json:"body_blocks,omitempty"`
	Excerpt            *string                    `json:"excerpt,omitempty"`
	Category           string                     `json:"category"`
	ImageIDs           []string                   `json:"image_ids"`
	Images             []Image                    `json:"images"`
	Status             string                     `json:"status"`
	Version            int64                      `json:"version"`
	SavedVersion       int64                      `json:"saved_version,omitempty"`
	AttemptID          *string                    `json:"attempt_id,omitempty"`
	CommandAttempt     *DraftAttemptResult        `json:"command_attempt,omitempty"`
	PublicRevision     *int64                     `json:"public_revision,omitempty"`
	PublicSnapshot     *ReviewSnapshot            `json:"public_snapshot,omitempty"`
	PublicVisible      *bool                      `json:"public_visible,omitempty"`
	SubmissionSnapshot *ReviewSnapshot            `json:"submission_snapshot,omitempty"`
	RejectionReason    string                     `json:"rejection_reason,omitempty"`
	CanSubmit          bool                       `json:"can_submit"`
	SubmitBlockers     []command.LocatedRejection `json:"submit_blockers"`
	SubmissionsPaused  bool                       `json:"submissions_paused"`
	CanEdit            bool                       `json:"can_edit"`
	CanWithdraw        bool                       `json:"can_withdraw"`
	CanDelete          bool                       `json:"can_delete"`
	UpdatedAt          time.Time                  `json:"updated_at"`
}

type draftView int

const (
	draftWrite draftView = iota
	draftList
	draftDetail
)

func (s *Service) draftProjection(ctx context.Context, db *gorm.DB, row entity.CommunityGuide, view draftView) (Draft, error) {
	out := Draft{
		ID: row.ID, Title: row.Title, Category: row.Category, Status: row.Status, ImageIDs: row.ImageIDs,
		Version: row.Version, AttemptID: row.ActiveAttempt, UpdatedAt: row.UpdatedAt.UTC(),
		CanEdit: row.Status != "pending", CanDelete: true, CanWithdraw: row.Status == "pending",
		SubmissionsPaused: s.pauseSubmissions,
	}
	doc, err := parseGuideBody(row.Body, row.ImageIDs)
	if err != nil {
		return out, err
	}
	available, err := guideImageAvailability(db, row.OwnerID, row.ImageIDs, false)
	if err != nil {
		return out, err
	}
	out.Images = imageProjections(row.ImageIDs, available, "")
	if view == draftList {
		out.Excerpt = &doc.excerpt
	} else {
		out.Body = &row.Body
	}
	if view == draftDetail {
		out.BodyBlocks = &doc.blocks
	}
	if err := draftAttempts(db, row, &out, view == draftDetail && row.Status == "pending"); err != nil {
		return out, err
	}
	if command.CommentExperience(ctx) && out.PublicRevision != nil {
		out.PublicVisible = new(!row.Hidden && row.FirstPublishedAt != nil && row.Status != "deleted")
	}
	var account entity.Account
	if err := db.Select("verification").Where("id=? AND lifecycle='active'", row.OwnerID).Take(&account).Error; err != nil {
		return out, missing(err)
	}
	allowed, err := publishingpolicy.Allowed(ctx, db, publishingpolicy.Guide, account.Verification)
	if err != nil {
		return out, err
	}
	out.SubmitBlockers = []command.LocatedRejection{}
	for _, blocker := range []struct {
		blocked bool
		code    string
	}{
		{row.Status == "pending", "REVIEW_PENDING"},
		{s.pauseSubmissions, "MODE_UNAVAILABLE"},
		{!allowed, "VERIFICATION_REQUIRED"},
	} {
		if blocker.blocked {
			out.SubmitBlockers = append(out.SubmitBlockers, command.LocatedRejection{Code: blocker.code})
		}
	}
	out.SubmitBlockers = append(out.SubmitBlockers, guideTextBlockers(row.Title, doc)...)
	out.SubmitBlockers = append(out.SubmitBlockers, guideImageBlockers(row.ImageIDs, doc, available, true)...)
	out.CanSubmit = len(out.SubmitBlockers) == 0
	return out, nil
}

func draftAttempts(db *gorm.DB, row entity.CommunityGuide, out *Draft, includeSnapshots bool) error {
	if includeSnapshots && row.ActiveAttempt == nil {
		return command.ErrNotFound
	}
	if row.PublicAttempt != nil {
		attempt, err := governancePublishedAttempt(db, row)
		if err != nil {
			return err
		}
		out.PublicRevision = &attempt.Revision
		if includeSnapshots {
			snapshot, err := snapshotProjection(db, row.OwnerID, attempt, false)
			if err != nil {
				return err
			}
			out.PublicSnapshot, out.PublicVisible = &snapshot, new(!row.Hidden && row.FirstPublishedAt != nil)
		}
	}
	if row.ActiveAttempt != nil {
		attempt, err := attemptRow(db, *row.ActiveAttempt, false)
		if err != nil {
			return err
		}
		if attempt.GuideID != row.ID || (includeSnapshots && attempt.Status != "pending") {
			return command.ErrNotFound
		}
		if attempt.Status == "rejected" {
			out.RejectionReason = attempt.Reason
		}
		if includeSnapshots {
			snapshot, err := snapshotProjection(db, row.OwnerID, attempt, false)
			if err != nil {
				return err
			}
			out.SubmissionSnapshot = &snapshot
		}
	}
	return nil
}

func guideTextBlockers(title string, doc guideDocument) []command.LocatedRejection {
	out := []command.LocatedRejection{}
	if !visibleGuideText(title) {
		out = append(out, command.LocatedRejection{Code: "GUIDE_TITLE_REQUIRED"})
	}
	if !doc.hasVisibleText {
		out = append(out, command.LocatedRejection{Code: "GUIDE_BODY_REQUIRED"})
	}
	return out
}

// OwnDraft 查询本人攻略及待审时的送审版和已审版。
func (s *Service) OwnDraft(ctx context.Context, token, rid, id string) (out Draft, err error) {
	owner, err := s.student(ctx, token, rid)
	if err != nil {
		return out, err
	}
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		row, err := guideRow(db, id, owner, false, false)
		if err != nil {
			return err
		}
		out, err = s.draftProjection(ctx, db, row, draftDetail)
		return err
	}, publicReadSnapshot)
	return out, err
}

// OwnDrafts 提供作者的攻略管理清单。
func (s *Service) OwnDrafts(ctx context.Context, token, rid, next string, limit int) (out Page[Draft], err error) {
	owner, err := s.student(ctx, token, rid)
	if err != nil {
		return out, err
	}
	if limit < 1 || limit > 50 {
		return out, command.ErrInvalid
	}
	scope := "mine:" + owner
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		q := liveGuides(db).Where("owner_id=?", owner)
		if next != "" {
			point, err := s.decodeCursor(next, scope)
			if err != nil {
				return err
			}
			q = applyCursor(q, point, "updated_at", "id")
		}
		var rows []entity.CommunityGuide
		if err := q.Order("updated_at DESC,id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) > limit {
			rows = rows[:limit]
			last := rows[len(rows)-1]
			out.NextCursor = s.encodeCursor(cursor{Scope: scope, At: last.UpdatedAt, ID: last.ID})
		}
		out.Items = make([]Draft, 0, len(rows))
		for _, row := range rows {
			item, err := s.draftProjection(ctx, db, row, draftList)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, item)
		}
		return nil
	}, publicReadSnapshot)
	return out, err
}

// SaveDraft 保存本人草稿并拒绝过期窗口或待审稿的覆盖。
func (s *Service) SaveDraft(ctx context.Context, token, key, rid, id string, input DraftInput) (out Draft, err error) {
	if id != "" && (!validID(id) || input.ExpectedVersion < 1) || id == "" && input.ExpectedVersion != 0 {
		return out, command.ErrInvalid
	}
	d := mutation{token: token, key: key, rid: rid, method: "POST", path: "/me/guides", kind: "draft.create", request: input}
	if id != "" {
		d.method, d.path, d.kind = "PUT", d.path+"/"+id+"/draft", "draft.save"
	}
	d.apply = func(tx *command.Tx) (string, error) {
		db, owner := tx.DB(), tx.Actor().ID
		var row entity.CommunityGuide
		if id == "" {
			row = entity.CommunityGuide{
				ID: uuid.NewString(), OwnerID: owner, Status: "draft", RecommendationVersion: 1,
			}
		} else {
			var err error
			row, err = guideRow(db, id, owner, false, true)
			if err != nil {
				return "", err
			}
			if row.Version != input.ExpectedVersion {
				return "", command.ErrVersionConflict
			}
			if row.Status == "pending" {
				return "", command.ErrReviewPending
			}
		}
		if !validCategory(input.Category) {
			return "", command.ErrInvalid
		}
		title, err := normalizeGuideTitle(input.Title)
		if err != nil {
			return "", err
		}
		body := normalizeGuideBody(input.Body)
		doc, err := parseGuideBody(body, input.ImageIDs)
		if err != nil {
			return "", err
		}
		available, err := guideImageAvailability(db, owner, input.ImageIDs, true)
		if err != nil {
			return "", err
		}
		if blockers := guideImageBlockers(input.ImageIDs, doc, available, false); len(blockers) != 0 {
			return "", &blockers[0]
		}
		row.Title, row.Body, row.Category, row.ImageIDs = title, body, input.Category, input.ImageIDs
		if row.Status == "published" {
			row.Status = "draft"
		}
		row.Version++
		row.UpdatedAt = tx.Now()
		if err := tx.SetResultVersion(row.ID, row.Version); err != nil {
			return "", err
		}
		if id == "" {
			return row.ID, db.Create(&row).Error
		}
		return row.ID, saveGuide(db, row)
	}
	d.resolve = func(tx *command.Tx, ref string) error {
		row, err := guideRow(tx.DB(), ref, tx.Actor().ID, false, true)
		if err != nil {
			return err
		}
		out, err = s.draftProjection(ctx, tx.DB(), row, draftWrite)
		if err != nil {
			return err
		}
		savedRef, version, present := tx.ResultVersion()
		if !present || savedRef != ref || version < 1 || version > row.Version {
			return command.ErrUnavailable
		}
		out.SavedVersion = version
		return nil
	}
	err = s.execute(ctx, d)
	return
}

// ApplyDraftAction 送审、撤回指定尝试或删除整篇攻略。
func (s *Service) ApplyDraftAction(ctx context.Context, token, key, rid, guideID, attemptID, action string, in VersionInput) (out Draft, err error) {
	if !validID(guideID) || in.ExpectedVersion < 1 {
		return out, command.ErrInvalid
	}
	d := mutation{token: token, key: key, rid: rid, kind: "draft." + action, request: in}
	root := "/me/guides/" + guideID
	switch action {
	case "submit":
		d.method, d.path = "POST", root+"/submissions"
	case "withdraw":
		if !validID(attemptID) {
			return out, command.ErrInvalid
		}
		d.method, d.path = "POST", root+"/submissions/"+attemptID+"/withdraw"
	case "delete":
		d.method, d.path = "DELETE", root
	default:
		return out, command.ErrInvalid
	}
	d.apply = func(tx *command.Tx) (string, error) {
		db := tx.DB()
		row, err := guideRow(db, guideID, tx.Actor().ID, false, true)
		if err != nil {
			return "", err
		}
		if row.Version != in.ExpectedVersion {
			return "", command.ErrVersionConflict
		}
		switch action {
		case "submit":
			err = s.submitDraft(ctx, tx, &row)
		case "withdraw":
			err = closeDraftAttempt(tx, &row, attemptID, "withdrawn")
		case "delete":
			if row.Status == "pending" && row.ActiveAttempt != nil {
				err = closeDraftAttempt(tx, &row, *row.ActiveAttempt, "closed")
			}
			row.Status, row.PublicAttempt = "deleted", nil
			row.Title, row.Body, row.ImageIDs = "", "", []string{}
			if err == nil {
				err = db.Where("guide_id=?", row.ID).Delete(&entity.CommunityGuideAttempt{}).Error
			}
			if err == nil {
				err = db.Where("guide_id=? AND status='pending'", row.ID).Model(&entity.CommunityGuideComment{}).
					Updates(map[string]any{"status": "closed", "version": gorm.Expr("version+1")}).Error
			}
		}
		if err != nil {
			return "", err
		}
		row.Version++
		row.UpdatedAt = tx.Now()
		if err := saveGuide(db, row); err != nil {
			return "", err
		}
		if action == "delete" {
			return row.ID, nil
		}
		return *row.ActiveAttempt, nil
	}
	d.resolve = func(tx *command.Tx, ref string) error {
		if action == "delete" {
			var row entity.CommunityGuide
			err := tx.DB().Where("id=? AND owner_id=? AND status='deleted'", ref, tx.Actor().ID).Take(&row).Error
			out = Draft{ID: row.ID, Status: row.Status, Version: row.Version}
			return missing(err)
		}
		// 先锁攻略，再读原尝试和当前稿。审核无法在投影中途更新同一尝试。
		row, err := guideRow(tx.DB(), guideID, tx.Actor().ID, false, true)
		if err != nil {
			return err
		}
		attempt, err := attemptRow(tx.DB(), ref, false)
		if err != nil {
			return err
		}
		if attempt.GuideID != row.ID {
			return command.ErrNotFound
		}
		out, err = s.draftProjection(ctx, tx.DB(), row, draftWrite)
		if err == nil {
			out.CommandAttempt = &DraftAttemptResult{
				ID: attempt.ID, Status: attempt.Status, Automatic: automaticallyApproved(attempt),
			}
		}
		return err
	}
	err = s.execute(ctx, d)
	return
}

func (s *Service) submitDraft(ctx context.Context, tx *command.Tx, row *entity.CommunityGuide) error {
	if row.Status == "pending" {
		return command.ErrReviewPending
	}
	if s.pauseSubmissions {
		return command.ErrModeUnavailable
	}
	policy, err := publishingpolicy.AdmitStudent(ctx, tx, publishingpolicy.Guide)
	if err != nil {
		return err
	}
	doc, err := reviewableGuideDocument(tx.DB(), row.OwnerID, row.Title, row.Body, row.Category, row.ImageIDs)
	if err != nil {
		return err
	}
	fields := []string{row.Title, doc.reviewBody}
	wechatReview, err := s.text.ForReview(ctx, tx, 3, fields...)
	if err != nil {
		return err
	}
	var hit bool
	if s.wordlists != nil {
		hit, err = s.wordlists(ctx, tx.DB(), fields)
		if err != nil {
			return err
		}
	}
	// 自动发布需要词库、微信文本和必要的图片检测均有明确结论。
	autoApprove := s.text != nil && !wechatReview && s.wordlists != nil && !hit && (len(row.ImageIDs) == 0 || s.image != nil)
	attempt := entity.CommunityGuideAttempt{
		ID: uuid.NewString(), GuideID: row.ID, Revision: row.Version + 1, Version: 1,
		Title: row.Title, Body: row.Body, Category: row.Category, ImageIDs: slices.Clone(row.ImageIDs),
		Status: "pending", PolicyVersion: policy, SubmittedAt: tx.Now(),
	}
	row.ActiveAttempt, row.Status = &attempt.ID, "pending"
	if autoApprove {
		now := tx.Now()
		attempt.Status, attempt.Version, attempt.DecidedAt = "approved", 2, &now
		// 空的运营操作者与明确的批准时刻共同标识系统决定。
		publishAttempt(row, attempt.ID, now)
	}
	if err := tx.DB().Create(&attempt).Error; err != nil {
		return err
	}
	return nil
}

func reviewableGuideDocument(db *gorm.DB, owner, title, body, category string, ids []string) (guideDocument, error) {
	if !validCategory(category) {
		return guideDocument{}, command.ErrInvalid
	}
	normalized, err := normalizeGuideTitle(title)
	if err != nil {
		return guideDocument{}, err
	}
	if normalized != title {
		return guideDocument{}, guideRejection("GUIDE_MARKDOWN_INVALID", nil, nil)
	}
	doc, err := parseGuideBody(body, ids)
	if err != nil {
		return doc, err
	}
	if blockers := guideTextBlockers(title, doc); len(blockers) != 0 {
		return doc, &blockers[0]
	}
	available, err := guideImageAvailability(db, owner, ids, true)
	if err != nil {
		return doc, err
	}
	if blockers := guideImageBlockers(ids, doc, available, true); len(blockers) != 0 {
		return doc, &blockers[0]
	}
	return doc, nil
}

func closeDraftAttempt(tx *command.Tx, row *entity.CommunityGuide, id, state string) error {
	if row.Status != "pending" || row.ActiveAttempt == nil || *row.ActiveAttempt != id {
		return command.ErrVersionConflict
	}
	result := tx.DB().Model(&entity.CommunityGuideAttempt{}).Where("id=? AND guide_id=? AND status='pending'", id, row.ID).
		Updates(map[string]any{"status": state, "version": gorm.Expr("version+1"), "decided_at": tx.Now()})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return command.ErrVersionConflict
	}
	row.Status = state
	return nil
}
