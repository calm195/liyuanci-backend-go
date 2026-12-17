package resourceplaza

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

type commentAudit struct {
	Action     string    `json:"action"`
	Reason     string    `json:"reason"`
	OperatorID string    `json:"operator_id"`
	CreatedAt  time.Time `json:"created_at"`
}

type commentCase struct {
	commentReceipt
	OfferingID  string         `json:"offering_id,omitempty"`
	CourseID    string         `json:"course_id,omitempty"`
	CourseName  string         `json:"course_name"`
	TeacherName string         `json:"teacher_name,omitempty"`
	CollegeName string         `json:"college_name,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	PublishedAt *time.Time     `json:"published_at"`
	Audit       []commentAudit `json:"audit"`
}

type commentReportCase struct {
	ID          string         `json:"id"`
	Status      string         `json:"status"`
	Version     int64          `json:"version"`
	CreatedAt   time.Time      `json:"created_at"`
	TypeCode    string         `json:"type_code"`
	TypeLabel   string         `json:"type_label"`
	Description string         `json:"description"`
	Decision    string         `json:"decision"`
	Reason      string         `json:"reason"`
	Comment     commentCase    `json:"comment"`
	Audit       []commentAudit `json:"audit"`
}

type commentPage[T any] struct {
	Items    []T   `json:"items"`
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}

// CommentDecision 是授课体验复核或举报处置所见版本和决定。
type CommentDecision struct {
	Decision       string `json:"decision"`
	Reason         string `json:"reason,omitempty"`
	ExpectVersion  int64  `json:"expected_version"`
	ContentVersion int64  `json:"content_version,omitempty"`
}

// ReadCommentCases 为已有内容审核及举报工作台提供独立种类，避免旧客户端解析新枚举。
func (s *Service) ReadCommentCases(ctx context.Context, token, rid, id string, q Query, reports bool) (out any, err error) {
	defer s.done("learning.comment.governance.read", rid, time.Now(), &err)
	err = s.transactionAccess(ctx, token, true, false, false, reports, func(db *gorm.DB, a actor) error {
		var e error
		switch {
		case id != "":
			if _, e = s.lockCaseParticipants(db, id, reports); e == nil {
				out, e = s.readCommentCase(db, a, id, reports)
			}
		case q.Page < 1 || q.Limit < 1 || q.Limit > 100:
			e = command.ErrInvalid
		case q.Q != "" || s.courseComments && q.Scope == "all":
			out, e = s.combinedCases(db, q, reports)
		case s.courseComments && q.Scope == "offering":
			other := *s
			other.courseComments = false
			if reports {
				out, e = other.commentReportPage(db, q)
			} else {
				out, e = other.commentCasePage(db, q)
			}
		case reports:
			out, e = s.commentReportPage(db, q)
		default:
			out, e = s.commentCasePage(db, q)
		}
		return e
	})
	return out, err
}

// lockCaseParticipants 在解密、写访问审计或更新案件前与注销串行。
// 作者与举报人的归属不可变；统一按账号顺序加锁，快照过期由外层重试整个事务。
func (s *Service) lockCaseParticipants(db *gorm.DB, id string, reports bool) (*command.Tx, error) {
	var accounts []string
	if reports {
		report, err := s.findCommentReport(db, id, false)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, report.ReporterID)
		id = report.TargetID
	}
	c, err := s.findComment(db, id, false)
	if err != nil {
		return nil, err
	}
	accounts = append(accounts, c.AuthorID)
	guard, err := command.LockPlan(db.Statement.Context, db, command.Discovery{Accounts: accounts}, s.cfg.Command.LockTimeout)
	if err != nil {
		return nil, err
	}
	for _, accountID := range accounts {
		account, ok := guard.Guard(accountID)
		if !ok || account.Lifecycle != "active" {
			return nil, command.ErrNotFound
		}
	}
	return guard, nil
}

func (s *Service) readCommentCase(db *gorm.DB, a actor, id string, reports bool) (any, error) {
	if reports {
		row, e := s.findCommentReport(db, id, false)
		if e != nil {
			return nil, e
		}
		if e = auditCommentAccess(db, a, row.ID); e != nil {
			return nil, e
		}
		return s.projectCommentReport(db, row, true)
	}
	row, e := s.findComment(db, id, false)
	if e != nil {
		return nil, e
	}
	if e = auditCommentAccess(db, a, id); e != nil {
		return nil, e
	}
	return s.projectCommentCase(db, row, true)
}

func auditCommentAccess(db *gorm.DB, a actor, id string) error {
	return db.Create(&entity.AccessAudit{
		ID: uuid.NewString(), ActorID: a.ID, SubjectRef: id, Purpose: "learning.comment.read",
		Outcome: "allowed", At: a.Now,
	}).Error
}

func pageOfCommentCases[T any](db *gorm.DB, q Query, dest *[]T) (int64, int, error) {
	var total int64
	query := db.Session(&gorm.Session{})
	if err := query.Count(&total).Error; err != nil {
		return 0, 0, err
	}
	page := min(q.Page, max(1, int((total+int64(q.Limit)-1)/int64(q.Limit))))
	err := db.Order("created_at DESC,id DESC").Offset((page - 1) * q.Limit).Limit(q.Limit).Find(dest).Error
	return total, page, err
}

func (s *Service) commentCasePage(db *gorm.DB, q Query) (commentPage[commentCase], error) {
	out := commentPage[commentCase]{Items: []commentCase{}, PageSize: q.Limit}
	base := s.commentRows(db).
		Where("EXISTS (SELECT 1 FROM public.accounts a WHERE a.id=author_id AND a.lifecycle='active')")
	if q.Status != "all" {
		base = base.Where("status='pending'")
	}
	var rows []commentRecord
	var err error
	out.Total, out.Page, err = pageOfCommentCases(base, q, &rows)
	if err != nil {
		return out, err
	}
	for _, row := range rows {
		item, e := s.projectCommentCase(db, row, false)
		if e != nil {
			return out, e
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

func (s *Service) commentReportBase(db *gorm.DB) *gorm.DB {
	return db.Model(&entity.Report{}).Where("target_kind=?", s.commentKind()).
		Where(`EXISTS (
			SELECT 1 FROM ` + s.commentTable() + ` c
			JOIN public.accounts author ON author.id=c.author_id AND author.lifecycle='active'
			JOIN public.accounts reporter ON reporter.id=reporter_id AND reporter.lifecycle='active'
			WHERE c.id=target_id AND c.id=content_id
		)`)
}

func (s *Service) commentReportPage(db *gorm.DB, q Query) (commentPage[commentReportCase], error) {
	out := commentPage[commentReportCase]{Items: []commentReportCase{}, PageSize: q.Limit}
	base := s.commentReportBase(db)
	if q.Status != "all" {
		base = base.Where("status IN ('pending','processing')")
	}
	var rows []entity.Report
	var err error
	out.Total, out.Page, err = pageOfCommentCases(base, q, &rows)
	if err != nil {
		return out, err
	}
	for _, row := range rows {
		item, e := s.projectCommentReport(db, row, false)
		if e != nil {
			return out, e
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

func (s *Service) findCommentReport(db *gorm.DB, id string, lock bool) (row entity.Report, err error) {
	query := s.commentReportBase(db)
	if lock {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err = query.Where("id=?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = command.ErrNotFound
	}
	return
}

func optionalText(text *string) string {
	if text != nil {
		return *text
	}
	return ""
}

func abbreviation(text string) string {
	if r := []rune(text); len(r) > 140 {
		return string(r[:140]) + "…"
	}
	return text
}

func (s *Service) projectCommentCase(db *gorm.DB, row commentRecord, detail bool) (commentCase, error) {
	out := commentCase{
		commentReceipt: commentReceipt{ID: row.ID, Version: row.Version, Reason: row.Reason, Status: row.Status},
		OfferingID:     row.OfferingID, CourseID: row.CourseID, CreatedAt: row.CreatedAt, PublishedAt: row.PublishedAt, Audit: []commentAudit{},
	}
	var fields struct{ CourseName, TeacherName, CollegeName string }
	// 注销开始后防止后台旧链接继续解密，清理任务可随后删除实体及审计。
	var e error
	if s.courseComments {
		e = db.Raw(`SELECT c.name course_name FROM public.learning_courses c JOIN public.accounts a ON a.id=? AND a.lifecycle='active' WHERE c.id=?`, row.AuthorID, row.CourseID).Take(&fields).Error
	} else {
		e = db.Raw(`SELECT c.name course_name,t.name teacher_name,k.name college_name`+
			offeringJoins+` JOIN public.accounts a ON a.id=? AND a.lifecycle='active' WHERE o.id=?`, row.AuthorID, row.subjectID()).Take(&fields).Error
	}
	if errors.Is(e, gorm.ErrRecordNotFound) {
		return out, command.ErrNotFound
	}
	if e != nil {
		return out, e
	}
	out.CourseName, out.TeacherName, out.CollegeName = fields.CourseName, fields.TeacherName, fields.CollegeName
	out.Body, e = s.commentBody(db, row)
	if e != nil {
		return out, e
	}
	if !detail {
		out.Body = abbreviation(out.Body)
		return out, nil
	}
	out.Audit, e = s.commentHistory(db, row.ID)
	return out, e
}

func (s *Service) projectCommentReport(db *gorm.DB, row entity.Report, detail bool) (commentReportCase, error) {
	out := commentReportCase{
		ID: row.ID, Version: row.Version, Status: "open", CreatedAt: row.CreatedAt,
		TypeCode: row.TypeCode, Reason: optionalText(row.DecisionReason), Audit: []commentAudit{},
	}
	switch row.Status {
	case "resolved":
		out.Status, out.Decision = "closed", "withdrawn"
		if row.HandlerID != nil {
			out.Decision = "offline"
		}
	case "rejected":
		out.Status, out.Decision = "closed", "dismissed"
	}
	if e := db.Model(&entity.ReportType{}).Where("code=?", row.TypeCode).Pluck("label", &out.TypeLabel).Error; e != nil {
		return out, e
	}
	if e := s.unsealApplication(db, "report_description", row.ID, row.DescriptionCipher, &out.Description); e != nil {
		return out, e
	}
	if !detail {
		out.Description = abbreviation(out.Description)
	}
	c, e := s.findComment(db, row.TargetID, false)
	if e != nil {
		return out, e
	}
	out.Comment, e = s.projectCommentCase(db, c, detail)
	if e != nil || !detail {
		return out, e
	}
	out.Audit, e = s.commentHistory(db, row.ID)
	if e == nil && len(out.Audit) == 0 && out.Decision == "offline" {
		// 同一正文下架会关闭其他关联案件；这些案件沿用实际下架审计。
		for _, item := range out.Comment.Audit {
			if item.Action == "offline" {
				out.Audit = append(out.Audit, item)
			}
		}
	}
	return out, e
}

func (s *Service) commentHistory(db *gorm.DB, id string) ([]commentAudit, error) {
	const prefix = "learning.comment."
	var rows []entity.ResourceAudit
	if e := db.Where("target_id=? AND operation LIKE 'learning.comment.%'", id).
		Order("created_at DESC,id DESC").Find(&rows).Error; e != nil {
		return nil, e
	}
	out := make([]commentAudit, 0, len(rows))
	for _, row := range rows {
		action := strings.TrimPrefix(row.Operation, prefix)
		item := commentAudit{Action: action, OperatorID: row.ActorID, CreatedAt: row.CreatedAt}
		if len(row.ReasonCipher) > 0 {
			var envelope securedata.Envelope
			if e := json.Unmarshal(row.ReasonCipher, &envelope); e != nil {
				return nil, e
			}
			body, e := s.codec.Decrypt(db.Statement.Context, securedata.Binding{
				Purpose: "resource_offline_reason", ObjectID: row.ID, Version: uint64(row.Version),
			}, envelope)
			if e != nil {
				return nil, e
			}
			e = json.Unmarshal(body, &item.Reason)
			clear(body)
			if e != nil {
				return nil, e
			}
		}
		out = append(out, item)
	}
	return out, nil
}

// DecideCommentCase 对同一记录校验所见版本，举报下架同时结案并刷新公开列表。
func (s *Service) DecideCommentCase(ctx context.Context, token, rid, key, id string, in CommentDecision, reports bool) (out any, err error) {
	defer s.done("learning.comment.governance.decide", rid, time.Now(), &err)
	in.Reason = strings.TrimSpace(in.Reason)
	required := in.Decision == "rejected" || in.Decision == "offline"
	if !validApplicationKey(key) || in.ExpectVersion < 1 || !validCommentText(in.Reason, required) {
		return nil, command.ErrInvalid
	}
	if reports && (in.ContentVersion < 1 || in.Decision != "dismissed" && in.Decision != "offline") ||
		!reports && (in.ContentVersion != 0 || in.Decision != "approved" && in.Decision != "rejected") {
		return nil, command.ErrInvalid
	}
	scope := s.commentScope("review.") + id
	if reports {
		scope = s.commentScope("report.") + id
	}
	err = s.transactionAccess(ctx, token, true, true, false, reports, func(db *gorm.DB, a actor) error {
		guard, e := s.lockCaseParticipants(db, id, reports)
		if e != nil {
			return e
		}
		a.Now = guard.Now()
		ref, e := s.commentCommand(db, a, key, scope, in, func() (string, error) {
			if reports {
				return id, s.decideCommentReport(db, a, id, in)
			}
			return id, s.reviewOfferingComment(db, a, guard, id, in)
		})
		if e != nil {
			return e
		}
		out, e = s.readCommentCase(db, a, ref, reports)
		return e
	})
	return out, err
}

func (s *Service) reviewOfferingComment(db *gorm.DB, a actor, guard *command.Tx, id string, in CommentDecision) error {
	if e := lockLearningCatalog(db); e != nil {
		return e
	}
	row, e := s.findComment(db, id, true)
	if e != nil {
		return e
	}
	account, ok := guard.Guard(row.AuthorID)
	if !ok {
		return command.ErrRetry
	}
	if row.Version != in.ExpectVersion {
		return command.ErrVersionConflict
	}
	if row.Status != "pending" {
		return command.ErrConflict
	}
	// 停用期间冻结短评复核的两个方向，保留详情供运营核对。
	if s.courseComments {
		if _, e = s.visibleSubject(db, row.CourseID); errors.Is(e, command.ErrNotFound) {
			return command.ErrConflict
		} else if e != nil {
			return e
		}
	}
	status, reason := "rejected", in.Reason
	if in.Decision == "approved" {
		if e = s.checkCommentApproval(db, a, row, account.Verification); e != nil {
			return e
		}
		status, reason = "published", ""
	}
	if e = s.moveOfferingComment(db, row, status, in.Decision, reason, a.Now); e != nil {
		return e
	}
	return s.audit(db, a, "learning.comment."+in.Decision, id, row.Version+1, in.Reason)
}

func (s *Service) checkCommentApproval(db *gorm.DB, a actor, row commentRecord, verified string) error {
	if verified != "verified" {
		return command.ErrConflict
	}
	blocked, e := hasRows(db, `SELECT 1 FROM public.penalties WHERE account_id=? AND action_kind IN ('mute','ban')
		AND revoked_at IS NULL AND starts_at<=? AND (ends_at IS NULL OR ends_at>?)`, row.AuthorID, a.Now, a.Now)
	if e != nil {
		return e
	}
	if blocked {
		return command.ErrConflict
	}
	if !s.courseComments {
		if _, e = s.visibleSubject(db, row.subjectID()); e != nil {
			return e
		}
	}
	if s.cfg.CheckLearningRules != nil {
		body, e := s.commentBody(db, row)
		if e != nil {
			return e
		}
		e = s.cfg.CheckLearningRules(db.Statement.Context, db, body)
		if errors.Is(e, command.ErrReviewPending) {
			return command.ErrContentViolation
		}
		return e
	}
	return nil
}

func (s *Service) decideCommentReport(db *gorm.DB, a actor, id string, in CommentDecision) error {
	report, e := s.findCommentReport(db, id, false)
	if e != nil {
		return e
	}
	// 所有关联举报先锁评论再锁案件，下架同一条正文时由首个决定完成全部结案。
	c, e := s.findComment(db, report.TargetID, true)
	if e != nil {
		return e
	}
	report, e = s.findCommentReport(db, id, true)
	if e != nil {
		return e
	}
	if report.Version != in.ExpectVersion || c.Version != in.ContentVersion {
		return command.ErrVersionConflict
	}
	if report.Status != "pending" && report.Status != "processing" || c.Status != "published" {
		return command.ErrConflict
	}
	if in.Decision == "offline" {
		if e = s.moveOfferingComment(db, c, "removed", "obsolete", in.Reason, a.Now); e != nil {
			return e
		}
		if e = s.closeOfferingReports(db, c.ID, &a.ID, in.Reason); e != nil {
			return e
		}
		if e = s.audit(db, a, "learning.comment.offline", c.ID, c.Version+1, in.Reason); e != nil {
			return e
		}
	} else if e = db.Model(&report).Updates(map[string]any{
		"status": "rejected", "handler_id": a.ID, "decision_reason": in.Reason, "version": report.Version + 1,
	}).Error; e != nil {
		return e
	}
	return s.audit(db, a, "learning.comment."+in.Decision, id, report.Version+1, in.Reason)
}
