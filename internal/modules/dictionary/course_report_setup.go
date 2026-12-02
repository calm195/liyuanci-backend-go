package dictionary

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
)

// ErrCourseReportConflict 表示保留代码或初始名称已用于其他配置，整批尚未发布。
var ErrCourseReportConflict = errors.New("课程举报类型配置冲突")

// ErrCourseReportUnavailable 表示严格模式缺少已发布的课程原因。
var ErrCourseReportUnavailable = errors.New("课程专用举报原因尚未发布")

// InitializeCourseReportTypes 是显式初始化步骤；重新执行保留运营改名和停用。
func InitializeCourseReportTypes(ctx context.Context, db *gorm.DB) error {
	defaults := []struct{ code, label string }{
		{"course_school_criticism", "非议学校"},
		{"course_teacher_criticism", "非议老师"},
		{"course_inaccurate", "内容不实"},
		{"course_provocation", "意图引战"},
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		h, err := reportWriteHead(ctx, tx)
		if err != nil {
			return err
		}
		added := []ReportType{}
		for i, seed := range defaults {
			var rows []entity.ReportType
			if err := tx.Where("code=? OR label=?", seed.code, seed.label).Find(&rows).Error; err != nil {
				return err
			}
			exists := false
			for _, row := range rows {
				if row.Code != seed.code || row.Scope != entity.LearningOfferingCommentKind {
					return fmt.Errorf("%w，请核对代码 %s", ErrCourseReportConflict, seed.code)
				}
				exists = true
			}
			if exists {
				continue
			}
			item := entity.ReportType{Code: seed.code, Label: seed.label, Scope: entity.LearningOfferingCommentKind, SortOrder: i + 1, Published: true}
			if err := tx.Create(&item).Error; err != nil {
				return err
			}
			added = append(added, reportTypeItem(item))
		}
		if len(added) == 0 {
			return nil
		}
		return recordCourseDictionaryChange(tx, h.Version+1, "course_report_init", []ReportType{}, added)
	})
}

// SetStrictCourseReports 显式切换旧客户端兼容期，不改变已受理案件或类型状态。
func SetStrictCourseReports(ctx context.Context, db *gorm.DB, strict bool) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		h, err := reportWriteHead(ctx, tx)
		if err != nil || h.StrictCourseReports == strict {
			return err
		}
		if strict {
			var count int64
			if err := tx.Model(&entity.ReportType{}).Where("scope=? AND published", entity.LearningOfferingCommentKind).Count(&count).Error; err != nil {
				return err
			}
			if count == 0 {
				return ErrCourseReportUnavailable
			}
		}
		previous := h.StrictCourseReports
		if err := tx.Model(&h).Update("strict_course_reports", strict).Error; err != nil {
			return err
		}
		return recordCourseDictionaryChange(tx, h.Version+1, "course_report_policy", previous, strict)
	})
}

func recordCourseDictionaryChange(tx *gorm.DB, version int64, source string, before, after any) error {
	previous, err := json.Marshal(before)
	if err != nil {
		return err
	}
	next, err := json.Marshal(after)
	if err != nil {
		return err
	}
	if err := tx.Model(&entity.DisplayDictionary{}).Where("id=1").Update("version", version).Error; err != nil {
		return err
	}
	return tx.Create(&entity.DisplayDictionaryAction{Version: version, Source: source, Before: previous, After: next, At: time.Now().UTC()}).Error
}
