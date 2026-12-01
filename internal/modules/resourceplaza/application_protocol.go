package resourceplaza

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// ApplicationFacts 只接收相应申请类型的目录事实。其余名称是服务端提交时的快照。
type ApplicationFacts struct {
	Name           string           `json:"name,omitempty"`
	Type           string           `json:"type,omitempty"`
	CollegeID      string           `json:"college_id,omitempty"`
	TeacherID      string           `json:"teacher_id,omitempty"`
	CourseID       string           `json:"course_id,omitempty"`
	ClassroomWeeks *int             `json:"classroom_weeks,omitempty"`
	LabWeeks       *int             `json:"lab_weeks,omitempty"`
	Grading        *LearningGrading `json:"grading,omitempty"`
	CollegeName    string           `json:"college_name,omitempty"`
	TeacherName    string           `json:"teacher_name,omitempty"`
	CourseName     string           `json:"course_name,omitempty"`
	CourseType     string           `json:"course_type,omitempty"`
	Credits        *int             `json:"credits,omitempty"`
	CreditCategory *string          `json:"credit_category,omitempty"`
	OfferingID     string           `json:"offering_id,omitempty"`
	CourseVersion  int64            `json:"course_version,omitempty"`
	Base           appRow           `json:"base,omitempty"`
	Changes        CreditChanges    `json:"changes,omitempty"`
}

// ApplicationInput 为三种申请共享的提交协议，版本指针区分缺失和值为零。
type ApplicationInput struct {
	ExpectedCourseVersion   *int64           `json:"expected_course_version,omitempty"`
	Type                    string           `json:"type"`
	Facts                   ApplicationFacts `json:"facts"`
	Note                    string           `json:"note,omitempty"`
	ResubmitsID             *string          `json:"resubmits_id,omitempty"`
	VoteChoice              *string          `json:"vote_choice,omitempty"`
	ExpectedOfferingVersion *int64           `json:"expected_offering_version,omitempty"`
	ExpectedVoteVersion     *int64           `json:"expected_vote_version,omitempty"`
}

// ApplicationDecision 描述审核员基于最新目录快照明确确认的动作。
type ApplicationDecision struct {
	Action          string `json:"action"`
	ExpectedVersion int64  `json:"expected_version"`
	ReviewToken     string `json:"review_token,omitempty"`
	TargetID        string `json:"target_id,omitempty"`
	ConfirmDistinct bool   `json:"confirm_distinct,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

// ApplicationQuery 绑定本人和后台列表、任课上下文的白名单筛选。
type ApplicationQuery struct {
	Type, Status, Q, Cursor, TeacherID, CourseID, OfferingID string
	Page, Limit                                              int
}

// ApplicationConflict 携带可由当前主体查看的具体阻断信息。
type ApplicationConflict struct {
	Cause         error    `json:"-"`
	Reason        string   `json:"reason"`
	Fields        []string `json:"fields,omitempty"`
	ApplicationID string   `json:"application_id,omitempty"`
}

func (e *ApplicationConflict) Error() string { return e.Reason }
func (e *ApplicationConflict) Unwrap() error { return e.Cause }
func blocked(reason string, fields ...string) *ApplicationConflict {
	return &ApplicationConflict{Cause: command.ErrConflict, Reason: reason, Fields: fields}
}

// applicationObject 在进入类型解析前验证字段集。可选字段的零值不能伪装成另一类型的字段。
func applicationObject(raw json.RawMessage, required, optional, nullable []string) (map[string]json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return nil, command.ErrInvalid
	}
	for _, key := range required {
		if _, ok := obj[key]; !ok {
			return nil, command.ErrInvalid
		}
	}
	for key, value := range obj {
		if !slices.Contains(required, key) && !slices.Contains(optional, key) || bytes.Equal(value, []byte("null")) && !slices.Contains(nullable, key) {
			return nil, command.ErrInvalid
		}
	}
	return obj, nil
}

// ParseApplication 严格验证事实字段、枚举、计分完整性和当前投票语义。
func ParseApplication(raw []byte, creditsEnabled bool) (in ApplicationInput, err error) {
	if err = json.Unmarshal(raw, &in); err != nil {
		return in, command.ErrInvalid
	}
	optional := []string{"resubmits_id", "note"}
	nullable := []string{"resubmits_id", "note"}
	if in.Type == "offering" {
		optional = append(optional, "expected_vote_version", "expected_offering_version", "vote_choice")
		nullable = append(nullable, "vote_choice")
	}
	if in.Type == "course_credit" && creditsEnabled {
		optional = append(optional, "expected_course_version")
	}
	obj, e := applicationObject(raw, []string{"type", "facts"}, optional, nullable)
	if e != nil {
		return in, e
	}
	var required, extra []string
	f := &in.Facts
	switch in.Type {
	case "teacher":
		required = []string{"name", "college_id"}
	case "course":
		required = []string{"name", "type"}
		if creditsEnabled {
			extra = []string{"credits", "credit_category"}
		}
	case "course_credit":
		if !creditsEnabled || in.ExpectedCourseVersion == nil || *in.ExpectedCourseVersion < 1 || !validAppVersion(*in.ExpectedCourseVersion) {
			return in, command.ErrInvalid
		}
		required = []string{"course_id", "changes"}
	case "offering":
		required = []string{"teacher_id", "course_id"}
		extra = []string{"classroom_weeks", "lab_weeks", "grading"}
		if creditsEnabled && in.ExpectedOfferingVersion != nil && *in.ExpectedOfferingVersion > 0 {
			required = append(required, "offering_id")
		}
	default:
		return in, command.ErrInvalid
	}
	facts, e := applicationObject(obj["facts"], required, extra, extra)
	if e != nil {
		return in, e
	}
	if f.Grading != nil {
		if _, e = applicationObject(facts["grading"], []string{"regular", "exam", "paper", "lab"}, nil, nil); e != nil {
			return in, e
		}
	}
	spec := LearningInput{Name: f.Name, CollegeID: f.CollegeID, Type: f.Type, TeacherID: f.TeacherID, CourseID: f.CourseID, ClassroomWeeks: f.ClassroomWeeks, LabWeeks: f.LabWeeks, Grading: f.Grading}
	spec.Credits, spec.CreditCategory = f.Credits, f.CreditCategory
	if in.Type == "course_credit" {
		spec.CourseID, err = ID(f.CourseID)
		if err == nil {
			err = f.Changes.validate()
		}
	} else {
		err = spec.validate(in.Type+"s", "create")
	}
	if err == nil && f.OfferingID != "" {
		f.OfferingID, err = ID(f.OfferingID)
	}
	if err != nil {
		return in, err
	}
	f.Name, f.CollegeID, f.CourseID, f.TeacherID = spec.Name, spec.CollegeID, spec.CourseID, spec.TeacherID
	if in.ResubmitsID != nil {
		v, e := ID(*in.ResubmitsID)
		if e != nil {
			return in, e
		}
		in.ResubmitsID = &v
	}
	in.Note, err = Text("description", in.Note)
	if err != nil || utf8.RuneCountInString(in.Note) > 200 {
		return in, command.ErrInvalid
	}
	if in.Type == "offering" {
		if in.ExpectedOfferingVersion == nil || !validAppVersion(*in.ExpectedOfferingVersion) || in.VoteChoice != nil && !slices.Contains(learningStyles, *in.VoteChoice) {
			return in, command.ErrInvalid
		}
		needVoteVersion := in.VoteChoice != nil && *in.ExpectedOfferingVersion > 0
		if needVoteVersion != (in.ExpectedVoteVersion != nil) || in.ExpectedVoteVersion != nil && !validAppVersion(*in.ExpectedVoteVersion) {
			return in, command.ErrInvalid
		}
	}
	return in, nil
}

func validAppVersion(v int64) bool { return v >= 0 && v <= MaxInteger }

// ParseApplicationDecision 约束每种审核动作的请求字段，拒绝客户端覆盖申请事实。
func ParseApplicationDecision(raw []byte, creditsEnabled bool) (d ApplicationDecision, err error) {
	if json.Unmarshal(raw, &d) != nil || d.ExpectedVersion < 1 || !validAppVersion(d.ExpectedVersion) {
		return d, command.ErrInvalid
	}
	required := []string{"action", "expected_version"}
	var optional []string
	switch d.Action {
	case "reject":
		required = append(required, "reason")
		d.Reason, err = Text("reason", d.Reason)
	case "adopt":
		required = append(required, "review_token", "target_id")
		d.TargetID, err = ID(d.TargetID)
	case "create":
		required = append(required, "review_token")
		optional = []string{"confirm_distinct"}
	case "apply_credit":
		if !creditsEnabled {
			return d, command.ErrInvalid
		}
		required = append(required, "review_token")
	case "fill", "approve_text":
		required = append(required, "review_token")
	default:
		return d, command.ErrInvalid
	}
	if err != nil || d.Action != "reject" && (len(d.ReviewToken) != 64 || strings.TrimSpace(d.ReviewToken) != d.ReviewToken) {
		return d, command.ErrInvalid
	}
	_, err = applicationObject(raw, required, optional, nil)
	return d, err
}

func exactLearningName(field string) string {
	return "translate(" + field + ",'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz')=?"
}
