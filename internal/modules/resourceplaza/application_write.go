package resourceplaza

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// applicationHash 将低熵姓名或说明的请求摘要绑定服务端密钥，避免从摘要枚举明文。
func (s *Service) applicationHash(value any) []byte {
	derive := hmac.New(sha256.New, s.cfg.Key)
	derive.Write([]byte("learning.application.request-body.v1"))
	mac := hmac.New(sha256.New, derive.Sum(nil))
	wire, _ := json.Marshal(value)
	mac.Write(wire)
	return mac.Sum(nil)
}

func writeKey(key string) []byte {
	h := sha256.Sum256([]byte(key))
	return h[:]
}

func validApplicationKey(key string) bool {
	return len(key) > 0 && len(key) <= 128 && !strings.ContainsFunc(key, func(r rune) bool { return r < 33 || r > 126 })
}

func lockCatalog(db *gorm.DB) error { return db.Exec("SELECT pg_advisory_xact_lock(624109181)").Error }

func (s *Service) submitReceipt(db *gorm.DB, a actor, r entity.LearningApplication) (appRow, error) {
	row, err := s.applicationProjection(db, a, r, true)
	if err != nil || r.Kind != "offering" || r.VoteState != "applied" {
		return row, err
	}
	o, err := combination(db, *r.TeacherID, *r.CourseID)
	if err != nil {
		return nil, err
	}
	if o != nil {
		receipt, e := s.styleResult(db, a, o.ID)
		if e != nil && !errors.Is(e, command.ErrNotFound) {
			return nil, e
		}
		if e == nil {
			row["vote_receipt"] = receipt
		}
	}
	return row, nil
}

// SubmitApplication 先识别已确认命令，再在目录锁内建单并处理本人的即时或延后选择。
func (s *Service) SubmitApplication(ctx context.Context, token, rid, key string, in ApplicationInput) (out any, err error) {
	defer s.done("learning.application.submit", rid, time.Now(), &err)
	if !validApplicationKey(key) {
		return nil, command.ErrInvalid
	}
	raw, _ := json.Marshal(in)
	if in, err = ParseApplication(raw, LearningCreditsEnabled(ctx)); err != nil {
		return nil, err
	}
	digest, keyHash := s.applicationHash(in), writeKey(key)
	err = s.transaction(ctx, token, false, true, func(db *gorm.DB, a actor) error {
		var prev []entity.LearningApplication
		if e := db.Where("applicant_id=? AND submit_key=?", a.ID, keyHash).Find(&prev).Error; e != nil {
			return e
		}
		if len(prev) > 0 {
			if !bytes.Equal(prev[0].SubmitHash, digest) {
				return command.ErrIdempotencyConflict
			}
			out, err = s.submitReceipt(db, a, prev[0])
			return err
		}
		// 申请人仍活跃时检测名称。主体锁保证同键重试不重检，慢外部请求不占用目录锁。
		source := applicationSource{Name: in.Facts.Name, Note: in.Note}
		textState := "none"
		if in.Type == "course" || in.Type == "teacher" {
			manual, e := s.checkApplicationName(db, a.ID, source.Name)
			if e != nil {
				return e
			}
			source.NameChecked = true
			if manual {
				textState = "required"
			}
		}
		if e := lockCatalog(db); e != nil {
			return e
		}
		if in.ResubmitsID != nil {
			parent, e := findApplication(db, a, *in.ResubmitsID)
			if e != nil {
				return e
			}
			if !canResubmit(parent, in) {
				return blocked("invalid_resubmission")
			}
		}
		r := entity.LearningApplication{
			ID: uuid.NewString(), ApplicantID: a.ID, Kind: in.Type,
			Status: "pending", Version: 1, SubmittedAt: a.Now,
			SubmitKey: keyHash, SubmitHash: digest, VoteState: "none",
			TextReviewState: textState, ResubmitsID: in.ResubmitsID,
		}
		f := in.Facts
		switch in.Type {
		case "course_credit":
			r.CourseID = &f.CourseID
			if e := prepareCreditApplication(db, a, in, &f); e != nil {
				return e
			}
		case "teacher":
			col, e := catalogRow(db, a, "colleges", f.CollegeID)
			if e != nil {
				return e
			}
			r.CollegeID = &f.CollegeID
			f.CollegeName = col["name"].(string)
		case "offering":
			r.TeacherID, r.CourseID = &f.TeacherID, &f.CourseID
			if e := s.submitOffering(db, a, in, &f, &r); e != nil {
				return e
			}
		}
		err = s.sealApplication(db, &r, f, source)
		if err != nil {
			return err
		}
		if e := db.Create(&r).Error; e != nil {
			return learningConflict(e)
		}
		out, err = s.submitReceipt(db, a, r)
		return err
	})
	return out, err
}

// canResubmit 保证重新提交沿用本人已驳回申请的目标，已有任课不能降级成新组合。
func canResubmit(parent entity.LearningApplication, in ApplicationInput) bool {
	if parent.Status != "rejected" || parent.Kind != in.Type {
		return false
	}
	if parent.Kind == "course_credit" {
		return parent.CourseID != nil && *parent.CourseID == in.Facts.CourseID
	}
	if parent.Kind != "offering" {
		return true
	}
	if parent.TeacherID == nil || *parent.TeacherID != in.Facts.TeacherID ||
		parent.CourseID == nil || *parent.CourseID != in.Facts.CourseID {
		return false
	}
	if parent.OfferingID == nil {
		// 旧补充单的即时选票证明开课在送审时已存在。其他缺少锚点的旧单仍绑定原组合。
		return parent.VoteState != "applied" || in.ExpectedOfferingVersion != nil && *in.ExpectedOfferingVersion > 0
	}
	return in.ExpectedOfferingVersion != nil && *in.ExpectedOfferingVersion > 0 &&
		(in.Facts.OfferingID == "" || *parent.OfferingID == in.Facts.OfferingID)
}

func (s *Service) submitOffering(db *gorm.DB, a actor, in ApplicationInput, f *ApplicationFacts, r *entity.LearningApplication) error {
	teacher, err := catalogRow(db, a, "teachers", f.TeacherID)
	if err != nil {
		return err
	}
	course, err := catalogRow(db, a, "courses", f.CourseID)
	if err != nil {
		return err
	}
	f.TeacherName, f.CourseName, f.CourseType, f.CollegeName = teacher["name"].(string), course["name"].(string), course["type"].(string), teacher["college_name"].(string)
	pending, e := pendingPair(db, a, f.TeacherID, f.CourseID)
	if e != nil {
		return e
	}
	if pending != "" {
		b := blocked("already_pending")
		b.ApplicationID = pending
		return b
	}
	o, err := combination(db, f.TeacherID, f.CourseID)
	if err != nil {
		return err
	}
	if f.OfferingID != "" && (o == nil || o.ID != f.OfferingID) {
		return blocked("offering_mismatch")
	}
	if o != nil {
		r.OfferingID = &o.ID
		f.OfferingID = o.ID
	}
	if o != nil && !o.Enabled {
		return blocked("unavailable_combination")
	}
	if o != nil && o.Version != *in.ExpectedOfferingVersion || o == nil && *in.ExpectedOfferingVersion != 0 {
		return command.ErrVersionConflict
	}
	if o != nil {
		current, err := catalogRow(db, a, "offerings", o.ID)
		if err != nil {
			return err
		}
		wire, _ := json.Marshal(f)
		var fields appRow
		if err = json.Unmarshal(wire, &fields); err != nil {
			return err
		}
		fill := false
		for _, key := range []string{"grading", "classroom_weeks", "lab_weeks"} {
			if fields[key] == nil {
				continue
			}
			if current[key] == nil {
				fill = true
				continue
			}
			if !equalWire(fields[key], current[key]) {
				return blocked("teaching_conflict", key)
			}
		}
		if !fill {
			return blocked("no_missing_information")
		}
	}
	if in.VoteChoice == nil {
		return nil
	}
	r.VoteChoice = in.VoteChoice
	r.VoteSeq, err = nextStyleIntent(db, a.ID, f.TeacherID, f.CourseID)
	if err != nil {
		return err
	}
	if o == nil {
		r.VoteState = "deferred"
		return nil
	}
	if err = s.saveStyle(db, a, o.ID, LearningInput{ExpectedVoteVersion: *in.ExpectedVoteVersion, Style: in.VoteChoice}); err != nil {
		return err
	}
	r.VoteState = "applied"
	return nil
}

// decisionReplay 校验已生效的同一后台命令，即使普通回执过期也不会二次处理。
func decisionReplay(r entity.LearningApplication, a actor, key, digest []byte) (bool, error) {
	if r.TextReviewerID != nil && *r.TextReviewerID == a.ID && bytes.Equal(r.TextReviewKey, key) {
		if !bytes.Equal(r.TextReviewHash, digest) {
			return false, command.ErrIdempotencyConflict
		}
		return true, nil
	}
	if r.Status == "pending" {
		return false, nil
	}
	if r.ReviewerID != nil && *r.ReviewerID == a.ID && bytes.Equal(r.DecisionKey, key) {
		if !bytes.Equal(r.DecisionHash, digest) {
			return false, command.ErrIdempotencyConflict
		}
		return true, nil
	}
	return false, command.ErrVersionConflict
}

func (s *Service) checkApplicationName(db *gorm.DB, account, name string) (bool, error) {
	if s.cfg.CheckLearningText == nil || name == "" {
		return false, command.ErrUnavailable
	}
	err := s.cfg.CheckLearningText(db.Statement.Context, db, account, name)
	switch {
	case errors.Is(err, command.ErrContentReview):
		return true, nil
	case errors.Is(err, command.ErrContentViolation), errors.Is(err, command.ErrReviewPending):
		return false, blocked("unsafe_text")
	default:
		return false, err
	}
}

func (s *Service) checkApplicationPublication(ctx context.Context, token, id string, d ApplicationDecision, keyHash, digest []byte) (requireManual bool, err error) {
	err = s.transaction(ctx, token, true, false, func(db *gorm.DB, a actor) error {
		r, e := findApplication(db, a, id)
		if e != nil {
			return e
		}
		replay, e := decisionReplay(r, a, keyHash, digest)
		if replay || e != nil {
			return e
		}
		if r.Version != d.ExpectedVersion {
			return command.ErrVersionConflict
		}
		v, e := s.reviewView(db, r)
		if e != nil {
			return e
		}
		if e = checkDecision(v, d); e != nil {
			return e
		}
		if r.Kind != "teacher" && r.Kind != "course" {
			return nil
		}
		if r.TextReviewState == "approved" {
			return nil
		}
		var src applicationSource
		if e = s.unsealApplication(db, "learning_application_source", r.ID, r.SourceCipher, &src); e != nil {
			return e
		}
		if src.NameChecked {
			return nil
		}
		// 旧待审原文没有送检凭据，只有微信实际返回通过或复核才能继续。
		requireManual, e = s.checkApplicationName(db, r.ApplicantID, src.Name)
		if errors.Is(e, command.ErrWeChatVisitExpired) {
			return blocked("applicant_visit_required")
		}
		return e
	})
	return requireManual, err
}

func (s *Service) lockApplication(ctx context.Context, db *gorm.DB, a actor, id string) (entity.LearningApplication, error) {
	found, e := findApplication(db, a, id)
	if e != nil {
		return entity.LearningApplication{}, e
	}
	// 后台主体已在 transaction 中获得锁，先锁申请人，再锁目录，与注销、投票的锁序一致。
	guards, e := command.LockPlan(ctx, db, command.Discovery{Accounts: []string{found.ApplicantID}}, s.cfg.Command.LockTimeout)
	if e != nil {
		return entity.LearningApplication{}, e
	}
	g, ok := guards.Guard(found.ApplicantID)
	if !ok || g.Lifecycle != "active" {
		return entity.LearningApplication{}, command.ErrNotFound
	}
	if e = lockCatalog(db); e != nil {
		return entity.LearningApplication{}, e
	}
	return findApplication(db, a, id)
}

// DecideApplication 先授权并检查公开文本，再锁定双方和目录复核事实，避免慢外部调用占据目录写锁。
func (s *Service) DecideApplication(ctx context.Context, token, rid, key, id string, d ApplicationDecision) (out any, err error) {
	defer s.done("learning.application.decision", rid, time.Now(), &err)
	if !validApplicationKey(key) {
		return nil, command.ErrInvalid
	}
	if id, err = ID(id); err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(d)
	if d, err = ParseApplicationDecision(raw, LearningCreditsEnabled(ctx)); err != nil {
		return nil, err
	}
	keyHash, digest := writeKey(key), s.applicationHash(d)
	var requireManual, markedManual bool
	if d.Action != "reject" && d.Action != "approve_text" {
		requireManual, err = s.checkApplicationPublication(ctx, token, id, d, keyHash, digest)
		if err != nil {
			return nil, err
		}
	}
	err = s.transaction(ctx, token, true, true, func(db *gorm.DB, a actor) error {
		r, e := s.lockApplication(ctx, db, a, id)
		if e != nil {
			return e
		}
		replay, e := decisionReplay(r, a, keyHash, digest)
		if e != nil {
			return e
		}
		if replay {
			out, e = s.fullApplication(db, a, r)
			return e
		}
		if r.Version != d.ExpectedVersion {
			return command.ErrVersionConflict
		}
		version := r.Version
		if d.Action == "reject" {
			r.Status = "rejected"
			r.ReasonCipher, e = s.encrypt(ctx, "learning_application_reason", r.ID, 1, d.Reason)
			if e != nil {
				return e
			}
			if r.VoteState == "deferred" {
				r.VoteState = "discarded"
			}
		} else {
			v, e := s.reviewView(db, r)
			if e != nil {
				return e
			}
			if e = checkDecision(v, d); e != nil {
				return e
			}
			if d.Action == "approve_text" || requireManual {
				if e = s.updateTextReview(db, a, r, d.Action == "approve_text", keyHash, digest); e != nil {
					return e
				}
				if requireManual {
					markedManual = true
					return nil
				}
				updated, e := findApplication(db, a, r.ID)
				if e != nil {
					return e
				}
				out, e = s.fullApplication(db, a, updated)
				return e
			}
			if r.Kind == "teacher" || r.Kind == "course" {
				if s.cfg.CheckLearningRules == nil {
					return command.ErrUnavailable
				}
				f, _, e := s.applicationFacts(db, r)
				if e != nil {
					return e
				}
				if e = s.cfg.CheckLearningRules(ctx, db, f["name"].(string)); e != nil {
					if errors.Is(e, command.ErrReviewPending) {
						return blocked("unsafe_text")
					}
					return e
				}
			}
			if e = s.publishApplication(db, a, &r, d, v); e != nil {
				return e
			}
			r.Status = "approved"
		}
		r.Version++
		r.ReviewerID = &a.ID
		r.DecidedAt = &a.Now
		r.DecisionKey = keyHash
		r.DecisionHash = digest
		changed := db.Model(&r).Where("status='pending' AND version=?", version).Select("version", "status", "vote_state", "reviewer_id", "decided_at", "decision_key", "decision_hash", "reason_cipher", "outcome", "target_id", "filled_fields", "credit_decision").Updates(&r)
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return command.ErrVersionConflict
		}
		if e = s.audit(db, a, "learning.application."+d.Action, id, r.Version, ""); e != nil {
			return e
		}
		out, e = s.fullApplication(db, a, r)
		return e
	})
	if err == nil && markedManual {
		return nil, blocked("text_review_pending")
	}
	return out, err
}

// updateTextReview 记录检测要求或人工结论，两者都只改变待审版本。
func (s *Service) updateTextReview(db *gorm.DB, a actor, r entity.LearningApplication, approved bool, key, digest []byte) error {
	next := r.Version + 1
	prior, op := "none", "text_required"
	updates := map[string]any{"version": next, "text_review_state": "required"}
	if approved {
		prior, op = "required", "approve_text"
		updates["text_review_state"] = "approved"
		updates["text_reviewed_at"], updates["text_reviewer_id"] = a.Now, a.ID
		updates["text_review_key"], updates["text_review_hash"] = key, digest
	}
	changed := db.Model(&r).Where("version=? AND status='pending' AND text_review_state=?", r.Version, prior).Updates(updates)
	if changed.Error != nil {
		return changed.Error
	}
	if changed.RowsAffected != 1 {
		return command.ErrVersionConflict
	}
	return s.audit(db, a, "learning.application."+op, r.ID, next, "")
}

func checkDecision(v applicationView, d ApplicationDecision) error {
	if d.ReviewToken != v.Token {
		return &ApplicationConflict{Cause: command.ErrVersionConflict, Reason: "review_changed"}
	}
	if !slices.Contains(v.Actions, d.Action) {
		var conflicts []string
		for _, f := range v.Comparisons {
			if f.State == "conflict" {
				conflicts = append(conflicts, f.Field)
			}
		}
		if len(conflicts) > 0 {
			return blocked("teaching_conflict", conflicts...)
		}
		return blocked("action_unavailable")
	}
	if d.Action == "create" && len(v.Candidates) > 0 && !d.ConfirmDistinct {
		return blocked("confirm_distinct")
	}
	if d.Action == "adopt" && !adoptable(v, d.TargetID) {
		return blocked("candidate_unavailable")
	}
	return nil
}

func (s *Service) publishApplication(db *gorm.DB, a actor, r *entity.LearningApplication, d ApplicationDecision, v applicationView) error {
	facts, _, e := s.applicationFacts(db, *r)
	if e != nil {
		return e
	}
	wire, e := json.Marshal(facts)
	if e != nil {
		return e
	}
	var f ApplicationFacts
	if e := json.Unmarshal(wire, &f); e != nil {
		return e
	}
	spec := LearningInput{Name: f.Name, Type: f.Type, CollegeID: f.CollegeID, TeacherID: f.TeacherID, CourseID: f.CourseID, Grading: f.Grading, ClassroomWeeks: f.ClassroomWeeks, LabWeeks: f.LabWeeks, Enabled: true, Credits: f.Credits, CreditCategory: f.CreditCategory}
	var target, outcome string
	filled := make([]string, 0, 3)
	switch d.Action {
	case "apply_credit":
		return s.applyCourseCredit(db, a, r, v)
	case "create":
		var e error
		target, e = s.saveLearning(db, a, r.Kind+"s", "create", "", spec)
		if e != nil {
			return learningConflict(e)
		}
		outcome = "created"
	case "adopt":
		target = d.TargetID
		outcome = "existing"
	case "fill":
		// 只写仍然缺失的键，避免全量目录更新把未提供的值或运营登记风格覆盖。
		target = v.Offering["id"].(string)
		outcome = "filled"
		values := map[string]any{"version": gorm.Expr("version+1")}
		for _, c := range v.Comparisons {
			if c.State != "fill" {
				continue
			}
			filled = append(filled, c.Field)
			switch c.Field {
			case "grading":
				values["regular"], values["exam"], values["paper"], values["lab"] = f.Grading.Regular, f.Grading.Exam, f.Grading.Paper, f.Grading.Lab
			case "classroom_weeks":
				values[c.Field] = *f.ClassroomWeeks
			case "lab_weeks":
				values[c.Field] = *f.LabWeeks
			}
		}
		changed := db.Model(&entity.LearningOffering{}).Where("id=? AND version=? AND version<?", target, int64(v.Offering["version"].(float64)), MaxInteger).Updates(values)
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return command.ErrVersionConflict
		}
	}
	if r.Kind == "offering" {
		if e := s.applyDeferredStyle(db, r, target); e != nil {
			return e
		}
	}
	r.Outcome = &outcome
	r.TargetID = &target
	r.FilledFields, _ = json.Marshal(filled)
	return nil
}
