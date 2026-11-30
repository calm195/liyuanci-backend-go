package resourceplaza

import (
	"errors"
	"slices"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// ValidResourceKind 识别课程归属使用的资料用途。
func ValidResourceKind(kind string) bool {
	return slices.Contains([]string{"courseware", "notes", "midterm_exam", "final_exam", "other"}, kind)
}

const availableOffering = `FROM public.learning_offerings o
	JOIN public.learning_teachers t ON t.id=o.teacher_id AND t.enabled
	JOIN public.learning_colleges c ON c.id=t.college_id AND c.enabled
	WHERE o.enabled`

// visibleMaterial 是学习入口、资料直达、下载和收藏共用的学生可见条件。
func visibleMaterial(db *gorm.DB) *gorm.DB {
	return db.Where(`resource_materials.status='published' AND NOT resource_materials.content_blocked
		AND EXISTS (SELECT 1 FROM public.resource_categories rc WHERE rc.id=resource_materials.category_id AND rc.enabled)
		AND (resource_materials.course_id IS NULL OR EXISTS (
			SELECT 1 FROM public.learning_courses lc WHERE lc.id=resource_materials.course_id AND lc.enabled))
		AND (resource_materials.offering_id IS NULL OR EXISTS (SELECT 1 ` + availableOffering + ` AND o.id=resource_materials.offering_id))`)
}

// lockLearningCatalog 在已有资料锁之前与目录治理互斥，防止已通过检查的引用在提交前被停用。
func lockLearningCatalog(db *gorm.DB) error {
	return db.Exec("SELECT pg_advisory_xact_lock_shared(624109181)").Error
}

func validateLearningBinding(db *gorm.DB, category entity.ResourceCategory, course, offering, kind string) error {
	if !category.IsCourse {
		if course != "" || offering != "" || kind != "" {
			return command.ErrInvalid
		}
		return nil
	}
	if course == "" || !ValidResourceKind(kind) {
		return command.ErrInvalid
	}
	var enabled bool
	if err := db.Raw("SELECT EXISTS (SELECT 1 FROM public.learning_courses WHERE id=? AND enabled)", course).Scan(&enabled).Error; err != nil {
		return err
	}
	if !enabled {
		return command.ErrConflict
	}
	if offering == "" {
		return nil
	}
	return validateLearningOffering(db, course, offering)
}

func validateLearningOffering(db *gorm.DB, course, offering string) error {
	var valid bool
	if err := db.Raw("SELECT EXISTS (SELECT 1 "+availableOffering+" AND o.course_id=? AND o.id=?)", course, offering).Scan(&valid).Error; err != nil {
		return err
	}
	if !valid {
		return command.ErrInvalid
	}
	return nil
}

func optionalValue(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func optionalBinding(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func setLearningBinding(row *entity.ResourceMaterial, input Input) {
	row.CourseID = optionalBinding(input.CourseID)
	row.OfferingID = optionalBinding(input.OfferingID)
	row.Kind = optionalBinding(input.ResourceKind)
}

func sameLearningBinding(row entity.ResourceMaterial, input Input) bool {
	return optionalValue(row.CourseID) == input.CourseID && optionalValue(row.OfferingID) == input.OfferingID &&
		optionalValue(row.Kind) == input.ResourceKind
}

func resolveResourceEntry(db *gorm.DB, q *Query) error {
	if q.EntryID == "" {
		return nil
	}
	var row entity.LearningEntry
	err := db.Select("version").Where("id=? AND enabled", q.EntryID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return command.ErrNotFound
	}
	q.entryVersion = row.Version
	return err
}

func learningResourceFilters(v *gorm.DB, q Query) *gorm.DB {
	if q.EntryID != "" {
		v = v.Where(`EXISTS (SELECT 1 FROM public.learning_entry_categories lec
			WHERE lec.entry_id=? AND lec.category_id=resource_materials.category_id)`, q.EntryID)
	}
	if q.CourseID != "" {
		v = v.Where("course_id=?", q.CourseID)
	}
	if q.OfferingID != "" {
		v = v.Where("offering_id=?", q.OfferingID)
	}
	if q.Scope == "common" {
		v = v.Where("course_id IS NOT NULL AND offering_id IS NULL")
	}
	if q.Kind != "" {
		v = v.Where("kind=?", q.Kind)
	}
	return v
}

type resourceLearningNames struct {
	ID                                   string
	CourseName, TeacherName, CollegeName *string
}

// readLearningNames 批量装配课程和教师名，常规资料页不查询学习目录。
func readLearningNames(db *gorm.DB, rows []entity.ResourceMaterial) (map[string]resourceLearningNames, error) {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.CourseID != nil {
			ids = append(ids, row.ID)
		}
	}
	result := make(map[string]resourceLearningNames, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	var names []resourceLearningNames
	err := db.Raw(`SELECT rm.id,lc.name AS course_name,lt.name AS teacher_name,lco.name AS college_name
		FROM public.resource_materials rm
		JOIN public.learning_courses lc ON lc.id=rm.course_id
		LEFT JOIN public.learning_offerings lo ON lo.id=rm.offering_id
		LEFT JOIN public.learning_teachers lt ON lt.id=lo.teacher_id
		LEFT JOIN public.learning_colleges lco ON lco.id=lt.college_id
		WHERE rm.id IN ?`, ids).Scan(&names).Error
	for _, row := range names {
		result[row.ID] = row
	}
	return result, err
}
