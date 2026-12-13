package resourceplaza

import (
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
)

// applyResourceImport 复用单条写入的校验、加密和审计，同批等价目录名称只创建一次。
func (s *Service) applyResourceImport(db *gorm.DB, a actor, plan []resourceImportPlanRow, result ResourceImportResult) error {
	ctx := db.Statement.Context
	newCategories := make(map[string]string)
	newCourses := make(map[string]string)
	for i, p := range plan {
		input := p.Input
		if p.Preview.NewCategory {
			categoryID, exists := newCategories[p.CategoryKey]
			if !exists {
				value, err := s.writeCategory(ctx, db, a, "category_create", "", Input{
					Name:    p.CategoryName,
					Enabled: true,
				}, entity.ResourceCategory{})
				if err != nil {
					return err
				}
				categoryID = value
				newCategories[p.CategoryKey] = categoryID
			}
			input.CategoryID = categoryID
		}
		if p.Preview.NewCourse {
			courseID, exists := newCourses[p.CourseKey]
			if !exists {
				course := LearningInput{
					Name:    p.CourseName,
					Type:    p.Preview.CourseType,
					Enabled: true,
				}
				if err := course.validate("courses", "create"); err != nil {
					return err
				}
				value, err := s.saveLearning(db, a, "courses", "create", "", course)
				if err != nil {
					return err
				}
				courseID = value
				newCourses[p.CourseKey] = courseID
			}
			input.CourseID = courseID
		}
		id, err := s.createMaterialWithID(ctx, db, a, "create", input, result.ResourceIDs[i])
		if err != nil {
			return err
		}
		if result.Mode == "publish" {
			if err := s.publishImportedMaterial(db, a, id, input.CategoryID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) publishImportedMaterial(db *gorm.DB, a actor, id, categoryID string) error {
	// 新资料尚未提交，其他事务无法改动它；目录锁仍保护已确认的分类和课程引用。
	row, err := material(db, id, a)
	if err != nil {
		return err
	}
	group, err := category(db, categoryID)
	if err != nil {
		return err
	}
	_, err = s.changeMaterial(db.Statement.Context, db, a, "publish", Input{ExpectedVersion: 1}, row, group)
	return err
}
