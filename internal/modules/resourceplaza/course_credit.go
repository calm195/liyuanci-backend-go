package resourceplaza

import (
	"encoding/json"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

type creditComparison struct {
	Field     string `json:"field"`
	Base      any    `json:"base"`
	Requested bool   `json:"requested"`
	Submitted any    `json:"submitted"`
	Current   any    `json:"current"`
	State     string `json:"state"`
}

type creditDecision struct {
	Before  appRow   `json:"before"`
	Applied []string `json:"applied_fields"`
}

func courseCreditValues(course appRow) appRow {
	return appRow{"credits": course["credits"], "credit_category": course["credit_category"]}
}

// prepareCreditApplication 在目录锁内固定首次提交的正式值，只保留学生实际申报的差异。
func prepareCreditApplication(db *gorm.DB, a actor, in ApplicationInput, f *ApplicationFacts) error {
	course, err := catalogRow(db, a, "courses", f.CourseID)
	if err != nil {
		return err
	}
	f.CourseVersion = int64(course["version"].(float64))
	if f.CourseVersion != *in.ExpectedCourseVersion {
		return command.ErrVersionConflict
	}
	f.CourseName = course["name"].(string)
	f.CourseType = course["type"].(string)
	f.Base = courseCreditValues(course)
	if _, provided := f.Changes["credit_category"]; provided && f.CourseType != "general_elective" {
		return command.ErrInvalid
	}
	effective := make(CreditChanges, len(f.Changes))
	for field, value := range f.Changes {
		if !equalWire(value, f.Base[field]) {
			effective[field] = value
		}
	}
	f.Changes = effective
	if len(f.Changes) == 0 {
		return blocked("no_credit_changes")
	}
	return nil
}

func reviewCourseCredit(db *gorm.DB, r entity.LearningApplication, f appRow, v *applicationView) error {
	course, err := catalogRow(db, actor{Admin: true}, "courses", *r.CourseID)
	if err != nil {
		return err
	}
	v.Course = course
	base, ok := f["base"].(map[string]any)
	changes, valid := f["changes"].(map[string]any)
	if !ok || !valid {
		return command.ErrUnavailable
	}
	for _, field := range creditFields {
		want, requested := changes[field]
		c := creditComparison{Field: field, Base: base[field], Requested: requested, Submitted: want, Current: course[field]}
		switch {
		case !requested:
			c.State = "skipped"
		case equalWire(want, c.Current):
			c.State = "same"
		case !equalWire(c.Base, c.Current):
			c.State = "changed"
		case c.Current == nil:
			c.State = "fill"
		default:
			c.State = "change"
		}
		v.CreditComparisons = append(v.CreditComparisons, c)
	}
	_, requestedCategory := changes["credit_category"]
	switch {
	case course["enabled"] != true:
		v.Reasons = append(v.Reasons, "目标课程已停用")
	case requestedCategory && course["type"] != "general_elective":
		v.Reasons = append(v.Reasons, "目标课程已改为专业课，无法发布通选学分类别")
	default:
		v.Actions = append(v.Actions, "apply_credit")
	}
	return nil
}

// applyCourseCredit 使用刚复核的课程版本增量写入，和申请决定、审计共同提交。
func (s *Service) applyCourseCredit(db *gorm.DB, a actor, r *entity.LearningApplication, v applicationView) error {
	updates := map[string]any{}
	decision := creditDecision{Before: courseCreditValues(v.Course), Applied: []string{}}
	for _, c := range v.CreditComparisons {
		if c.Requested && c.State != "same" {
			updates[c.Field] = c.Submitted
			decision.Applied = append(decision.Applied, c.Field)
		}
	}
	outcome := "existing"
	if len(updates) > 0 {
		version := int64(v.Course["version"].(float64))
		updates["version"] = version + 1
		changed := db.Model(&entity.LearningCourse{}).Where("id=? AND version=? AND version<?", *r.CourseID, version, MaxInteger).Updates(updates)
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return command.ErrVersionConflict
		}
		if err := s.audit(db, a, "learning.courses.update", *r.CourseID, version+1, ""); err != nil {
			return err
		}
		outcome = "updated"
	}
	r.Outcome, r.TargetID = &outcome, r.CourseID
	r.FilledFields = json.RawMessage("[]")
	var err error
	r.CreditDecision, err = json.Marshal(decision)
	return err
}
