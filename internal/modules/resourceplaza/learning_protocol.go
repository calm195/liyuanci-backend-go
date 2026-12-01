package resourceplaza

import (
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// LearningQuery 描述学习目录检索条件；页码只用于管理端。
type LearningQuery struct {
	Name, Q, Type, CollegeID, TeacherID, CourseID, Enabled, Cursor string
	Page, Limit                                                    int
	Credits                                                        int    `json:",omitempty"`
	CreditCategory                                                 string `json:",omitempty"`
}

// LearningGrading 保存已知的四项整数百分比。
type LearningGrading struct {
	Regular int `json:"regular"`
	Exam    int `json:"exam"`
	Paper   int `json:"paper"`
	Lab     int `json:"lab"`
}

// LearningGuide 保存当前指南的完整正文及可验证来源。
type LearningGuide struct {
	AcademicYear string  `json:"academic_year"`
	Audience     string  `json:"audience"`
	Source       string  `json:"source"`
	Body         string  `json:"body"`
	UpdatedDate  string  `json:"updated_date"`
	SourceURL    *string `json:"source_url"`
}

// LearningInput 只由相应动作的必填字段解析而来。
type LearningInput struct {
	Name                string           `json:"name"`
	Enabled             bool             `json:"enabled"`
	Type                string           `json:"type"`
	CollegeID           string           `json:"college_id"`
	TeacherID           string           `json:"teacher_id"`
	CourseID            string           `json:"course_id"`
	Style               *string          `json:"style"`
	ClassroomWeeks      *int             `json:"classroom_weeks"`
	LabWeeks            *int             `json:"lab_weeks"`
	Grading             *LearningGrading `json:"grading"`
	SortOrder           int              `json:"sort_order"`
	CategoryIDs         []string         `json:"category_ids"`
	DraftGuide          *LearningGuide   `json:"draft_guide"`
	ExpectedVersion     int64            `json:"expected_version"`
	ExpectedVoteVersion int64            `json:"expected_vote_version"`
	Credits             *int             `json:"credits,omitempty"`
	CreditCategory      *string          `json:"credit_category,omitempty"`
}

var courseTypes = []string{"general_elective", "professional_required", "professional_elective"}
var learningStyles = []string{"strict", "balanced", "relaxed"}

// LearningFields 返回每个学习目录命令要求的精确字段集。
func LearningFields(kind, action string) []string {
	switch action {
	case "vote":
		return []string{"style", "expected_vote_version"}
	case "publish", "withdraw":
		return []string{"expected_version"}
	}
	var keys []string
	switch kind {
	case "colleges":
		keys = []string{"name", "enabled"}
	case "courses":
		keys = []string{"name", "type", "enabled"}
	case "teachers":
		keys = []string{"name", "college_id", "enabled"}
	case "offerings":
		keys = []string{"course_id", "teacher_id", "style", "classroom_weeks", "lab_weeks", "grading", "enabled"}
	case "entries":
		keys = []string{"name", "category_ids", "sort_order", "enabled", "draft_guide"}
	}
	if action == "update" {
		keys = append(keys, "expected_version")
	}
	return keys
}

func (in *LearningInput) validate(kind, action string) error {
	if in.ExpectedVersion < 0 || in.ExpectedVersion > MaxInteger || in.ExpectedVoteVersion < 0 || in.ExpectedVoteVersion > MaxInteger {
		return command.ErrInvalid
	}
	if action != "create" && action != "vote" && in.ExpectedVersion < 1 {
		return command.ErrInvalid
	}
	if in.Style != nil && !slices.Contains(learningStyles, *in.Style) {
		return command.ErrInvalid
	}
	if action == "vote" || action == "publish" || action == "withdraw" {
		return nil
	}
	if kind != "offerings" {
		name, e := Text("title", in.Name)
		if e != nil {
			return e
		}
		in.Name = name
	}
	var e error
	switch kind {
	case "teachers":
		in.CollegeID, e = ID(in.CollegeID)
	case "courses":
		if !slices.Contains(courseTypes, in.Type) || !validCourseCredits(in.Type, in.Credits, in.CreditCategory) {
			return command.ErrInvalid
		}
	case "offerings":
		if in.CourseID, e = ID(in.CourseID); e != nil {
			return e
		}
		if in.TeacherID, e = ID(in.TeacherID); e != nil {
			return e
		}
		for _, weeks := range []*int{in.ClassroomWeeks, in.LabWeeks} {
			if weeks != nil && (*weeks < 0 || int64(*weeks) > 2147483647) {
				return command.ErrInvalid
			}
		}
		if g := in.Grading; g != nil {
			total := 0
			for _, n := range []int{g.Regular, g.Exam, g.Paper, g.Lab} {
				if n < 0 || n > 100 {
					return command.ErrInvalid
				}
				total += n
			}
			if total != 100 {
				return command.ErrInvalid
			}
		}
	case "entries":
		if in.SortOrder < 0 || in.SortOrder > 9999 || in.CategoryIDs == nil || len(in.CategoryIDs) > 100 {
			return command.ErrInvalid
		}
		seen := map[string]bool{}
		for i, id := range in.CategoryIDs {
			id, e = ID(id)
			if e != nil || seen[id] {
				return command.ErrInvalid
			}
			seen[id] = true
			in.CategoryIDs[i] = id
		}
		slices.Sort(in.CategoryIDs)
		if g := in.DraftGuide; g != nil {
			for _, v := range []struct {
				s   string
				max int
			}{{g.AcademicYear, 100}, {g.Source, 500}, {g.Audience, 500}, {g.Body, 10000}} {
				if !utf8.ValidString(v.s) || utf8.RuneCountInString(v.s) > v.max || strings.ContainsRune(v.s, 0) {
					return command.ErrInvalid
				}
			}
			if g.UpdatedDate != "" {
				if _, err := time.Parse(time.DateOnly, g.UpdatedDate); err != nil {
					return command.ErrInvalid
				}
			}
			if g.SourceURL != nil {
				u, err := url.ParseRequestURI(*g.SourceURL)
				if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || len(*g.SourceURL) > 2048 {
					return command.ErrInvalid
				}
			}
		}
	}
	return e
}
