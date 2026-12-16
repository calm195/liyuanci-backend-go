package resourceplaza_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
)

func exerciseResourceImport(t *testing.T, db *gorm.DB, service *resourceplaza.Service, admin, otherAdmin, crisis string) {
	t.Helper()
	t.Run("重名选择和目录漂移", func(t *testing.T) {
		testResourceImportCatalog(t, db, service, admin, otherAdmin, crisis)
	})
	t.Run("失败回滚和同键重放", func(t *testing.T) {
		testResourceImportRollback(t, db, service, admin)
	})
}

func testResourceImportCatalog(t *testing.T, db *gorm.DB, service *resourceplaza.Service, admin, otherAdmin, crisis string) {
	t.Helper()
	ctx := context.Background()
	firstCollege := entity.LearningCollege{ID: uuid.NewString(), Name: "批量匹配学院甲", Enabled: true, Version: 1}
	secondCollege := entity.LearningCollege{ID: uuid.NewString(), Name: "批量匹配学院乙", Enabled: true, Version: 1}
	firstTeacher := entity.LearningTeacher{ID: uuid.NewString(), Name: "Test Lin", CollegeID: firstCollege.ID, Enabled: true, Version: 1}
	secondTeacher := entity.LearningTeacher{ID: uuid.NewString(), Name: "TEST LIN", CollegeID: secondCollege.ID, Enabled: true, Version: 1}
	firstCourse := entity.LearningCourse{ID: uuid.NewString(), Name: "Test Database", Type: "professional_required", Enabled: true, Version: 1}
	secondCourse := entity.LearningCourse{ID: uuid.NewString(), Name: "TEST DATABASE", Type: "professional_required", Enabled: true, Version: 1}
	disabled := entity.LearningCourse{ID: uuid.NewString(), Name: "停用导入课程", Type: "general_elective", Enabled: false, Version: 1}
	firstOffering := entity.LearningOffering{ID: uuid.NewString(), CourseID: firstCourse.ID, TeacherID: firstTeacher.ID, Enabled: true, Version: 1}
	secondOffering := entity.LearningOffering{ID: uuid.NewString(), CourseID: firstCourse.ID, TeacherID: secondTeacher.ID, Enabled: true, Version: 1}
	for _, row := range []any{
		&firstCollege, &secondCollege, &firstTeacher, &secondTeacher, &firstCourse, &secondCourse,
		&disabled, &firstOffering, &secondOffering,
	} {
		mustImportDomain(t, db.Create(row).Error)
	}
	row := resourceplaza.ResourceImportRow{
		RowNumber: 5, Title: "隔离匹配课程课件", Category: "课程", DownloadURL: "https://example.invalid/course",
		Course: " test database ", CourseType: "专业必修课", Teacher: " test lin ", Kind: "课件",
	}
	rows := []resourceplaza.ResourceImportRow{row}
	preview := func(choices ...resourceplaza.ResourceImportChoice) resourceplaza.ResourceImportPreview {
		t.Helper()
		result, err := service.PreviewResourceImport(ctx, admin, "", rows, choices)
		mustImportDomain(t, err)
		if len(result.Rows) != 1 {
			t.Fatalf("应返回一行预览：%+v", result)
		}
		return result
	}
	result := preview()
	if result.PreviewToken != "" || len(result.Rows[0].CourseOptions) != 2 {
		t.Fatalf("应要求从两条已启用同名课程中选择：%+v", result)
	}
	choice := resourceplaza.ResourceImportChoice{RowNumber: 5, CourseID: firstCourse.ID}
	result = preview(choice)
	if result.PreviewToken != "" || len(result.Rows[0].OfferingOptions) != 2 {
		t.Fatalf("应要求从两条同名教师的开课中选择：%+v", result)
	}
	choice.OfferingID = secondOffering.ID
	result = preview(choice)
	if result.PreviewToken == "" || result.Rows[0].MatchedOffering != "TEST LIN · 批量匹配学院乙" {
		t.Fatalf("应确认所选开课：%+v", result)
	}
	choices := []resourceplaza.ResourceImportChoice{choice}
	_, err := service.CommitResourceImport(ctx, otherAdmin, "", "import-scope", rows, choices, result.PreviewToken, "draft")
	if !errors.Is(err, command.ErrInvalid) {
		t.Fatalf("其他管理员不应使用原预览令牌：%v", err)
	}
	_, err = service.PreviewResourceImport(ctx, crisis, "", rows, choices)
	if !errors.Is(err, command.ErrForbidden) {
		t.Fatalf("危机运营不应获得资料导入预览：%v", err)
	}
	mustImportDomain(t, db.Model(&entity.LearningOffering{}).Where("id=?", secondOffering.ID).
		Updates(map[string]any{"enabled": false, "version": 2}).Error)
	_, err = service.CommitResourceImport(ctx, admin, "", "import-scope", rows, choices, result.PreviewToken, "draft")
	if !errors.Is(err, resourceplaza.ErrResourceImportPreviewStale) {
		t.Fatalf("开课停用后原预览必须失效：%v", err)
	}
	choice.OfferingID = firstOffering.ID
	result = preview(choice)
	committed, err := service.CommitResourceImport(
		ctx, admin, "", "import-scope", rows, []resourceplaza.ResourceImportChoice{choice}, result.PreviewToken, "draft",
	)
	mustImportDomain(t, err)
	var material entity.ResourceMaterial
	mustImportDomain(t, db.Where("id=?", committed.ResourceIDs[0]).Take(&material).Error)
	if material.OfferingID == nil || *material.OfferingID != firstOffering.ID || material.CourseID == nil ||
		*material.CourseID != firstCourse.ID || material.Status != "draft" {
		t.Fatalf("保存的资料归属不符：%+v", material)
	}
	rows[0].Course, rows[0].Teacher, rows[0].CourseType = disabled.Name, "", ""
	result = preview()
	if result.PreviewToken != "" || result.Rows[0].NewCourse || len(result.Rows[0].Issues) == 0 {
		t.Fatalf("不能以新建课程绕过已停用的同名课程：%+v", result)
	}
}

func testResourceImportRollback(t *testing.T, db *gorm.DB, service *resourceplaza.Service, admin string) {
	t.Helper()
	ctx := context.Background()
	rows := []resourceplaza.ResourceImportRow{
		{RowNumber: 2, Title: "合成原子批次资料", Category: "Atomic Import", DownloadURL: "https://example.invalid/one"},
		{RowNumber: 3, Title: "合成原子批次笔记", Category: "atomic import", DownloadURL: "https://example.invalid/two"},
		{RowNumber: 4, Title: "合成课程课件", Category: "课程", DownloadURL: "https://example.invalid/three",
			Course: "Atomic Course", CourseType: "专业选修课", Kind: "课件"},
		{RowNumber: 5, Title: "隔离触发批量失败", Category: "课程", DownloadURL: "https://example.invalid/four",
			Course: " atomic course ", Kind: "笔记"},
	}
	conflicting := slices.Clone(rows)
	conflicting[3].CourseType = "通选课"
	result, err := service.PreviewResourceImport(ctx, admin, "", conflicting, nil)
	mustImportDomain(t, err)
	if result.PreviewToken != "" || len(result.Rows[2].Issues) == 0 || len(result.Rows[3].Issues) == 0 {
		t.Fatalf("同批同名课程的课型冲突应阻止提交：%+v", result)
	}
	result, err = service.PreviewResourceImport(ctx, admin, "", rows, nil)
	mustImportDomain(t, err)
	if result.PreviewToken == "" || result.Rows[3].CourseType != "professional_elective" {
		t.Fatalf("同名课程应可共用已填写的课型：%+v", result)
	}
	const removeConstraint = "ALTER TABLE public.resource_materials DROP CONSTRAINT IF EXISTS synthetic_import_rollback"
	mustImportDomain(t, db.Exec(`
		ALTER TABLE public.resource_materials ADD CONSTRAINT synthetic_import_rollback
		CHECK (title <> '隔离触发批量失败')
	`).Error)
	t.Cleanup(func() { mustImportDomain(t, db.Exec(removeConstraint).Error) })
	const key = "atomic-import-domain-test"
	if _, err = service.CommitResourceImport(ctx, admin, "", key, rows, nil, result.PreviewToken, "publish"); err == nil {
		t.Fatal("应由最后一行触发事务失败")
	}
	assertImportDomainCount(t, db, &entity.ResourceCategory{}, 0, "name_key=?", "atomic import")
	assertImportDomainCount(t, db, &entity.LearningCourse{}, 0, "name=?", "Atomic Course")
	assertImportDomainCount(t, db, &entity.ResourceMaterial{}, 0, "title=?", rows[0].Title)
	mustImportDomain(t, db.Exec(removeConstraint).Error)
	committed, err := service.CommitResourceImport(ctx, admin, "", key, rows, nil, result.PreviewToken, "publish")
	mustImportDomain(t, err)
	replayed, err := service.CommitResourceImport(ctx, admin, "", key, rows, nil, "旧预览已失效", "publish")
	mustImportDomain(t, err)
	if committed.Count != len(rows) || !slices.Equal(committed.ResourceIDs, replayed.ResourceIDs) {
		t.Fatalf("相同幂等键应回读原批次：首次 %+v，重放 %+v", committed, replayed)
	}
	_, err = service.CommitResourceImport(ctx, admin, "", key, rows, nil, result.PreviewToken, "draft")
	if !errors.Is(err, command.ErrIdempotencyConflict) {
		t.Fatalf("同键不同发布模式应冲突：%v", err)
	}
	assertImportDomainCount(t, db, &entity.ResourceMaterial{}, 4, "id IN ? AND status='published' AND version=2 AND first_published_at=published_at", committed.ResourceIDs)
	assertImportDomainCount(t, db, &entity.ResourceAudit{}, 8, "target_id IN ? AND operation IN ('create','publish')", committed.ResourceIDs)
	assertImportDomainCount(t, db, &entity.ResourceCategory{}, 1, "name_key=? AND enabled", "atomic import")
	assertImportDomainCount(t, db, &entity.LearningCourse{}, 1, "name=? AND enabled", "Atomic Course")
}

func mustImportDomain(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func assertImportDomainCount(t *testing.T, db *gorm.DB, model any, want int64, filter string, args ...any) {
	t.Helper()
	var count int64
	mustImportDomain(t, db.Model(model).Where(filter, args...).Count(&count).Error)
	if count != want {
		t.Fatalf("%T 条件 %q 得到 %d 条，应为 %d 条", model, filter, count, want)
	}
}
