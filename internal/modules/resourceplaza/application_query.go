package resourceplaza

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

type appRow = map[string]any

func catalogRow(db *gorm.DB, a actor, kind, id string) (appRow, error) {
	base, err := learningSource(db, a, kind)
	if err != nil {
		return nil, err
	}
	rows, err := directoryRows(base.Where("d.id=?", id))
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, command.ErrNotFound
	}
	return rows[0], nil
}

func combination(db *gorm.DB, teacher, course string) (*entity.LearningOffering, error) {
	var row entity.LearningOffering
	err := db.Where("teacher_id=? AND course_id=?", teacher, course).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &row, err
}

func findApplication(db *gorm.DB, a actor, id string) (r entity.LearningApplication, err error) {
	q := applicationScope(db, a).Where("learning_applications.id=?", id)
	err = q.Take(&r).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = command.ErrNotFound
	}
	if err == nil && r.Kind == "course_credit" && !LearningCreditsEnabled(db.Statement.Context) {
		err = blocked("learning_upgrade_required")
	}
	// 历史未通过的申请只有在已有开课上才可能即时计票。教师和课程的组合唯一，
	// 且开课不能换绑，因而可在读取旧单时恢复该确切目标，供重提和审批共同复核。
	if err == nil && r.Kind == "offering" && r.Status != "approved" && r.OfferingID == nil && r.VoteState == "applied" {
		var o *entity.LearningOffering
		o, err = combination(db, *r.TeacherID, *r.CourseID)
		if err == nil && o != nil {
			r.OfferingID = &o.ID
		}
	}
	return
}

func applicationScope(db *gorm.DB, a actor) *gorm.DB {
	q := db.Model(&entity.LearningApplication{})
	if !a.Admin {
		return q.Where("applicant_id=?", a.ID)
	}
	return q.Where("EXISTS (SELECT 1 FROM public.accounts a WHERE a.id=learning_applications.applicant_id AND a.lifecycle='active')")
}

func pendingPair(db *gorm.DB, a actor, teacher, course string) (string, error) {
	var id string
	err := applicationScope(db, a).Where("teacher_id=? AND course_id=? AND status='pending'", teacher, course).Select("id").Scan(&id).Error
	return id, err
}

func (s *Service) offeringContext(db *gorm.DB, a actor, teacherID, courseID string) (appRow, error) {
	teacher, err := catalogRow(db, a, "teachers", teacherID)
	if err != nil {
		return nil, err
	}
	course, err := catalogRow(db, a, "courses", courseID)
	if err != nil {
		return nil, err
	}
	o, err := combination(db, teacherID, courseID)
	if err != nil {
		return nil, err
	}
	var offering appRow
	if o != nil && o.Enabled {
		offering, err = catalogRow(db, a, "offerings", o.ID)
		if err != nil {
			return nil, err
		}
	}
	pending, err := pendingPair(db, a, teacherID, courseID)
	if err != nil {
		return nil, err
	}
	return appRow{"teacher": teacher, "course": course, "offering": offering, "my_pending_application_id": nonempty(pending), "can_apply": !a.Muted && (o == nil || o.Enabled)}, nil
}

func nonempty(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func (s *Service) applicationProjection(db *gorm.DB, a actor, r entity.LearningApplication, detail bool) (appRow, error) {
	f, note, e := s.applicationFacts(db, r)
	if e != nil {
		return nil, e
	}
	if !LearningCreditsEnabled(db.Statement.Context) {
		delete(f, "credits")
		delete(f, "credit_category")
		delete(f, "offering_id")
	} else if r.OfferingID != nil {
		f["offering_id"] = *r.OfferingID
	}
	var reason *string
	if detail && len(r.ReasonCipher) > 0 {
		var msg string
		if e = s.unsealApplication(db, "learning_application_reason", r.ID, r.ReasonCipher, &msg); e != nil {
			return nil, e
		}
		reason = &msg
	}
	row := appRow{"id": r.ID, "type": r.Kind, "status": r.Status, "version": r.Version, "submitted_at": r.SubmittedAt, "facts": f, "note": nil,
		"resubmits_id": r.ResubmitsID, "decided_at": r.DecidedAt, "rejection_reason": reason, "result": nil}
	if detail {
		row["note"] = note
	}
	if !a.Admin {
		row["vote_choice"], row["vote_state"], row["vote_receipt"] = r.VoteChoice, r.VoteState, nil
	}
	if r.TargetID == nil {
		return row, nil
	}
	public := actor{ID: r.ApplicantID}
	var available bool
	var err error
	switch r.Kind {
	case "offering":
		available, err = hasRows(db, "SELECT 1"+offeringJoins+" WHERE o.id=? AND "+activeOffering, *r.TargetID)
	default:
		kind := r.Kind + "s"
		if r.Kind == "course_credit" {
			kind = "courses"
		}
		base, e := learningSource(db, public, kind)
		if e != nil {
			return nil, e
		}
		var count int64
		err = base.Where("d.id=?", *r.TargetID).Count(&count).Error
		available = count != 0
	}
	if err != nil {
		return nil, err
	}
	result := appRow{"outcome": r.Outcome, "target_id": r.TargetID, "available": available, "filled_fields": r.FilledFields}
	if r.Kind == "course_credit" {
		var decision creditDecision
		if err := json.Unmarshal(r.CreditDecision, &decision); err != nil {
			return nil, err
		}
		result["applied_fields"] = decision.Applied
	}
	if r.Kind == "offering" {
		result["course_id"], result["teacher_id"] = r.CourseID, r.TeacherID
	}
	row["result"] = result
	return row, nil
}

func (s *Service) applicationList(db *gorm.DB, a actor, q ApplicationQuery) (any, error) {
	if q.Limit < 1 || q.Limit > 100 || a.Admin && (q.Page < 1 || q.Page > 1000000) || !a.Admin && (q.Page != 0 || q.Q != "") {
		return nil, command.ErrInvalid
	}

	base := applicationScope(db, a)
	if !LearningCreditsEnabled(db.Statement.Context) {
		base = base.Where("kind<>?", "course_credit")
	}
	if q.Type != "" {
		base = base.Where("kind=?", q.Type)
	}
	if q.Status != "" && q.Status != "all" {
		base = base.Where("status=?", q.Status)
	}
	if q.Q != "" {
		return s.searchApplications(db, base, a, q)
	}
	cursorQ := Query{Cursor: q.Cursor, Limit: q.Limit}
	scope := "learning.applications/" + q.Type + "/" + q.Status
	if LearningCreditsEnabled(db.Statement.Context) {
		scope += "/credits"
	}
	after, err := s.after(a, scope, cursorQ)
	if err != nil {
		return nil, err
	}
	if after.ID != "" {
		base = base.Where("(submitted_at,id)<(?,?::uuid)", after.At, after.ID)
	}
	page, paging, err := command.NumberedPage(base, q.Page, q.Limit)
	if err != nil {
		return nil, err
	}
	var records []entity.LearningApplication
	if err = page.Order("submitted_at DESC,id DESC").Find(&records).Error; err != nil {
		return nil, err
	}
	var next *string
	if len(records) > q.Limit {
		records = records[:q.Limit]
		last := records[len(records)-1]
		next, err = s.next(a, scope, cursorQ, cursor{ID: last.ID, At: last.SubmittedAt})
		if err != nil {
			return nil, err
		}
	}
	items := make([]any, 0, len(records))
	for _, r := range records {
		row, e := s.applicationProjection(db, a, r, false)
		if e != nil {
			return nil, e
		}
		items = append(items, row)
	}
	return resourcePage(items, next, paging), nil
}

// ReadApplications 只在当前账号的授权快照中返回目录上下文、本人记录或审核队列。
func (s *Service) ReadApplications(ctx context.Context, token, rid, op, id string, q ApplicationQuery, admin bool) (out any, err error) {
	defer s.done("learning.application."+op, rid, time.Now(), &err)
	err = s.transaction(ctx, token, admin, false, func(db *gorm.DB, a actor) error {
		switch op {
		case "context":
			if q.OfferingID != "" {
				o, e := catalogRow(db, a, "offerings", q.OfferingID)
				if e != nil {
					return e
				}
				q.TeacherID, q.CourseID = o["teacher_id"].(string), o["course_id"].(string)
			}
			out, err = s.offeringContext(db, a, q.TeacherID, q.CourseID)
		case "list":
			out, err = s.applicationList(db, a, q)
		case "detail":
			var r entity.LearningApplication
			r, err = findApplication(db, a, id)
			if err != nil {
				return err
			}
			out, err = s.fullApplication(db, a, r)
		default:
			return command.ErrInvalid
		}
		return err
	})
	return out, err
}

func (s *Service) fullApplication(db *gorm.DB, a actor, r entity.LearningApplication) (appRow, error) {
	row, err := s.applicationProjection(db, a, r, true)
	if err != nil || !a.Admin {
		return row, err
	}
	view, err := s.reviewView(db, r)
	if err != nil {
		return nil, err
	}
	if r.Kind == "course_credit" {
		row["course"] = view.Course
		row["comparisons"] = view.CreditComparisons
	}
	row["text_review_state"] = r.TextReviewState
	row["candidates"], row["offering"], row["combination_status"] = view.Candidates, view.Offering, view.Combination
	if r.Kind != "course_credit" {
		row["comparisons"] = view.Comparisons
	}
	row["allowed_actions"], row["blocking_reasons"], row["review_token"] = view.Actions, view.Reasons, view.Token
	return row, nil
}

type fieldComparison struct {
	Field     string `json:"field"`
	Submitted any    `json:"submitted"`
	Current   any    `json:"current"`
	State     string `json:"state"`
}
type applicationView struct {
	Course            appRow
	CreditComparisons []creditComparison
	Candidates        []appRow
	Offering          appRow
	Combination       string
	Comparisons       []fieldComparison
	Actions, Reasons  []string
	Token             string
}

func equalWire(a, b any) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

func factsWire(r entity.LearningApplication) (appRow, error) {
	var m appRow
	err := json.Unmarshal(r.Facts, &m)
	return m, err
}

func (s *Service) reviewView(db *gorm.DB, r entity.LearningApplication) (v applicationView, err error) {
	v = applicationView{Candidates: []appRow{}, Combination: "absent", Comparisons: []fieldComparison{}, Actions: []string{}, Reasons: []string{}}
	f, _, err := s.applicationFacts(db, r)
	if err != nil {
		return v, err
	}
	var references []appRow
	var ready, eligible bool
	eligible, err = eligibleApplicant(db, r.ApplicantID)
	if err != nil {
		return v, err
	}
	if !eligible {
		v.Reasons = append(v.Reasons, "申请人当前已失去投稿资格")
	}
	admin := actor{Admin: true}
	switch r.Kind {
	case "course_credit":
		if err = reviewCourseCredit(db, r, f, &v); err != nil {
			return v, err
		}
		references = append(references, v.Course)
	case "teacher", "course":
		ready = true
		if r.CollegeID != nil {
			var col appRow
			col, err = catalogRow(db, admin, "colleges", *r.CollegeID)
			if err != nil {
				return v, err
			}
			references = append(references, col)
			ready = col["enabled"] == true
		}
		base, e := learningSource(db, admin, r.Kind+"s")
		if e != nil {
			return v, e
		}
		v.Candidates, err = directoryRows(base.Where(exactLearningName("d.name"), Fold(f["name"].(string))).Order("d.id"))
		if err != nil {
			return v, err
		}
		canAdopt := false
		for _, c := range v.Candidates {
			matches := c["enabled"] == true
			if r.Kind == "teacher" {
				matches = matches && c["college_id"] == f["college_id"]
			} else {
				matches = matches && c["type"] == f["type"]
			}
			c["can_adopt"] = matches
			canAdopt = canAdopt || matches
		}
		if ready {
			v.Actions = append(v.Actions, "create")
			if canAdopt {
				v.Actions = append(v.Actions, "adopt")
			}
		} else {
			v.Reasons = append(v.Reasons, "所属学院已停用")
		}
	case "offering":
		for _, ref := range []struct{ kind, id string }{{"teachers", *r.TeacherID}, {"courses", *r.CourseID}} {
			x, e := catalogRow(db, admin, ref.kind, ref.id)
			if e != nil {
				return v, e
			}
			references = append(references, x)
		}
		college, e := catalogRow(db, admin, "colleges", references[0]["college_id"].(string))
		if e != nil {
			return v, e
		}
		references = append(references, college)
		ready = references[0]["enabled"] == true && references[1]["enabled"] == true && college["enabled"] == true
		o, e := combination(db, *r.TeacherID, *r.CourseID)
		if e != nil {
			return v, e
		}
		if r.OfferingID != nil && (o == nil || o.ID != *r.OfferingID) {
			ready = false
			v.Reasons = append(v.Reasons, "原任课关系已变化")
		}
		if o != nil {
			v.Offering, e = catalogRow(db, admin, "offerings", o.ID)
			if e != nil {
				return v, e
			}
			v.Combination = "enabled"
			if !o.Enabled {
				v.Combination = "disabled"
			}
		}
		var fill, conflict bool
		for _, key := range []string{"grading", "classroom_weeks", "lab_weeks"} {
			want, have := f[key], v.Offering[key]
			state := "skipped"
			switch {
			case want == nil && have == nil:
				state = "empty"
			case want == nil:
			case have == nil:
				state = "fill"
				fill = true
			case equalWire(want, have):
				state = "same"
			default:
				state = "conflict"
				conflict = true
			}
			v.Comparisons = append(v.Comparisons, fieldComparison{key, want, have, state})
		}
		switch {
		case !ready:
			v.Reasons = append(v.Reasons, "课程、教师或所属学院已停用")
		case v.Combination == "disabled":
			v.Reasons = append(v.Reasons, "同一任课关系已停用")
		case conflict:
			v.Reasons = append(v.Reasons, "申请值与已登记的教学信息冲突")
		case o == nil:
			v.Actions = append(v.Actions, "create")
		case fill:
			v.Actions = append(v.Actions, "fill")
		default:
			v.Actions = append(v.Actions, "adopt")
		}
	}
	if r.TextReviewState == "required" {
		v.Actions = []string{"approve_text"}
		v.Reasons = append(v.Reasons, "微信要求人工复核本次申请原文")
	}
	if !LearningCreditsEnabled(db.Statement.Context) && r.Kind == "course" && (f["credits"] != nil || f["credit_category"] != nil) {
		v.Actions = nil
		v.Reasons = append(v.Reasons, "请更新管理端以核对课程学分")
	}
	if !eligible {
		v.Actions = []string{}
	}
	v.Actions = append(v.Actions, "reject")
	if r.Status != "pending" {
		v.Actions = []string{}
	}
	blob, _ := json.Marshal([]any{r.ID, r.Version, references, v.Candidates, v.Offering})
	hash := sha256.Sum256(blob)
	v.Token = hex.EncodeToString(hash[:])
	return v, nil
}

func eligibleApplicant(db *gorm.DB, id string) (bool, error) {
	return hasRows(db, `SELECT 1 FROM public.accounts a WHERE a.id=? AND a.lifecycle='active' AND a.verification='verified'
 AND NOT EXISTS(SELECT 1 FROM public.penalties p WHERE p.account_id=a.id AND p.action_kind IN ('mute','ban') AND p.revoked_at IS NULL AND p.starts_at<=clock_timestamp() AND (p.ends_at IS NULL OR p.ends_at>clock_timestamp()))`, id)
}

func adoptable(v applicationView, id string) bool {
	if v.Combination == "enabled" {
		return v.Offering["id"] == id
	}
	return slices.ContainsFunc(v.Candidates, func(c appRow) bool { return c["id"] == id && c["can_adopt"] == true })
}
