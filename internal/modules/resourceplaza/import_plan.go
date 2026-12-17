package resourceplaza

import (
	"fmt"
	"slices"
	"strings"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
)

type resourceImportLabel struct {
	Text string
	Code string
}

var resourceImportCourseTypes = []resourceImportLabel{
	{"通选课", "general_elective"},
	{"专业必修课", "professional_required"},
	{"专业选修课", "professional_elective"},
}

var resourceImportKinds = []resourceImportLabel{
	{"课件", "courseware"},
	{"笔记", "notes"},
	{"期中试卷", "midterm_exam"},
	{"期末试卷", "final_exam"},
	{"其他", "other"},
}

// ResourceImportCourseTypeLabels 返回 Excel 课程类型下拉列表的显示文字。
func ResourceImportCourseTypeLabels() []string {
	return resourceImportLabelTexts(resourceImportCourseTypes)
}

// ResourceImportKindLabels 返回 Excel 资料用途下拉列表的显示文字。
func ResourceImportKindLabels() []string {
	return resourceImportLabelTexts(resourceImportKinds)
}

func resourceImportLabelTexts(values []resourceImportLabel) []string {
	texts := make([]string, 0, len(values))
	for _, value := range values {
		texts = append(texts, value.Text)
	}
	return texts
}

func resourceImportLabelCode(values []resourceImportLabel, text string) string {
	for _, value := range values {
		if value.Text == text {
			return value.Code
		}
	}
	return ""
}

// resourceImportPlanRow 记录在当前目录快照中确认的操作和所依赖的版本。
type resourceImportPlanRow struct {
	Preview ResourceImportPreviewRow
	Input   Input

	CategoryName    string
	CategoryKey     string
	CategoryVersion int64
	CourseName      string
	CourseKey       string
	CourseVersion   int64
	OfferingVersion int64
	TeacherVersion  int64
	CollegeVersion  int64
}

type resourceImportOffering struct {
	ID              string
	CourseID        string
	TeacherName     string
	CollegeName     string
	Usable          bool
	OfferingVersion int64
	TeacherVersion  int64
	CollegeVersion  int64
}

type resourceImportCatalog struct {
	Categories map[string]entity.ResourceCategory
	Courses    map[string][]entity.LearningCourse
	Offerings  map[string]map[string][]resourceImportOffering
}

func appendImportKey(keys []string, value string) []string {
	key := Fold(value)
	if !slices.Contains(keys, key) {
		keys = append(keys, key)
	}
	return keys
}

func loadResourceImportCatalog(db *gorm.DB, rows []ResourceImportRow) (catalog resourceImportCatalog, err error) {
	catalog = resourceImportCatalog{
		Categories: make(map[string]entity.ResourceCategory),
		Courses:    make(map[string][]entity.LearningCourse),
		Offerings:  make(map[string]map[string][]resourceImportOffering),
	}
	var categories, courses, teachers []string
	for _, row := range rows {
		if value, err := Text("name", row.Category); err == nil {
			categories = appendImportKey(categories, value)
		}
		if value, err := Text("title", row.Course); err == nil {
			courses = appendImportKey(courses, value)
		}
		if value, err := Text("title", row.Teacher); err == nil {
			teachers = appendImportKey(teachers, value)
		}
	}
	if len(categories) != 0 {
		var entries []entity.ResourceCategory
		if err = db.Where("name_key IN ?", categories).Find(&entries).Error; err != nil {
			return catalog, err
		}
		for _, entry := range entries {
			catalog.Categories[entry.NameKey] = entry
		}
	}
	if len(courses) == 0 {
		return catalog, nil
	}
	const foldedName = "translate(btrim(name, ?), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')"
	var entries []entity.LearningCourse
	if err = db.Where(foldedName+" IN ?", whitespace, courses).Order("id").Find(&entries).Error; err != nil {
		return catalog, err
	}
	var courseIDs []string
	for _, entry := range entries {
		key := Fold(strings.Trim(entry.Name, whitespace))
		catalog.Courses[key] = append(catalog.Courses[key], entry)
		if entry.Enabled {
			courseIDs = append(courseIDs, entry.ID)
		}
	}
	if len(courseIDs) == 0 || len(teachers) == 0 {
		return catalog, nil
	}
	var offerings []resourceImportOffering
	err = db.Raw(`
		SELECT o.id, o.course_id, t.name AS teacher_name, c.name AS college_name,
		       (o.enabled AND t.enabled AND c.enabled) AS usable,
		       o.version AS offering_version, t.version AS teacher_version, c.version AS college_version
		  FROM public.learning_offerings o
		  JOIN public.learning_teachers t ON t.id = o.teacher_id
		  JOIN public.learning_colleges c ON c.id = t.college_id
		 WHERE o.course_id IN ?
		   AND translate(btrim(t.name, ?), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') IN ?
		 ORDER BY o.id
	`, courseIDs, whitespace, teachers).Scan(&offerings).Error
	if err != nil {
		return catalog, err
	}
	for _, offering := range offerings {
		if catalog.Offerings[offering.CourseID] == nil {
			catalog.Offerings[offering.CourseID] = make(map[string][]resourceImportOffering)
		}
		key := Fold(strings.Trim(offering.TeacherName, whitespace))
		group := catalog.Offerings[offering.CourseID]
		group[key] = append(group[key], offering)
	}
	return catalog, nil
}

func (p *resourceImportPlanRow) issue(field, message string) {
	p.Preview.Issues = append(p.Preview.Issues, ResourceImportIssue{Field: field, Message: message})
}

func importPreviewText(value string) string {
	if len(value) <= 400 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= 100 {
		return value
	}
	return string(runes[:100]) + "…"
}

func importOptionalName(p *resourceImportPlanRow, field, value string) string {
	value = strings.Trim(value, whitespace)
	if value == "" {
		return ""
	}
	name, err := Text("title", value)
	if err != nil {
		p.issue(field, "请填写 1–100 字的有效名称。")
	}
	return name
}

func importRowType(p *resourceImportPlanRow, value, choice string) {
	planned := ""
	if value != "" {
		planned = resourceImportLabelCode(resourceImportCourseTypes, value)
		p.Preview.CourseType = importPreviewText(value)
		if planned == "" {
			p.issue("course_type", "课型仅支持"+strings.Join(ResourceImportCourseTypeLabels(), "、")+"。")
			return
		}
	}
	if choice != "" {
		switch {
		case !slices.Contains(courseTypes, choice):
			p.issue("course_type", "请选择有效的课型。")
		case planned != "" && planned != choice:
			p.issue("course_type", "预览选择与表格填写的课型不一致。")
		default:
			planned = choice
		}
	}
	if planned != "" {
		p.Preview.CourseType = planned
	}
}

func prepareImportRow(row ResourceImportRow, choice ResourceImportChoice, catalog resourceImportCatalog) resourceImportPlanRow {
	var p resourceImportPlanRow
	p.Preview = ResourceImportPreviewRow{
		RowNumber:       row.RowNumber,
		Title:           importPreviewText(strings.Trim(row.Title, whitespace)),
		Category:        importPreviewText(strings.Trim(row.Category, whitespace)),
		Course:          importPreviewText(strings.Trim(row.Course, whitespace)),
		Teacher:         importPreviewText(strings.Trim(row.Teacher, whitespace)),
		Issues:          make([]ResourceImportIssue, 0),
		CourseOptions:   make([]ResourceImportOption, 0),
		OfferingOptions: make([]ResourceImportOption, 0),
	}

	var err error
	if p.Input.Title, err = Text("title", row.Title); err != nil {
		p.issue("title", "请填写 1–100 字的有效标题。")
	}
	if p.Input.Description, err = Text("description", row.Description); err != nil {
		p.issue("description", "简介最多 2,000 字，请检查内容。")
	}
	if p.Input.DownloadURL, err = Text("download_url", row.DownloadURL); err != nil {
		p.issue("download_url", "请填写有效的 HTTP 或 HTTPS 下载链接，最多 2,048 字节。")
	}
	code, err := Text("extraction_code", row.ExtractionCode)
	if err != nil {
		p.issue("extraction_code", "提取码最多 64 字，请检查内容。")
	}
	if code != "" {
		p.Input.ExtractionCode = &code
	}

	name, err := Text("name", row.Category)
	if err != nil {
		p.issue("category", "请填写 1–30 字的有效分类名称。")
		return p
	}
	p.CategoryKey = Fold(name)
	p.CategoryName = name
	category, found := catalog.Categories[p.CategoryKey]
	hasCourseFields := p.Preview.Course != "" || p.Preview.Teacher != "" ||
		strings.Trim(row.CourseType, whitespace) != "" || strings.Trim(row.Kind, whitespace) != "" ||
		choice.CourseID != "" || choice.OfferingID != "" || choice.CourseType != ""
	switch {
	case !found && hasCourseFields:
		p.issue("category", "填写课程相关字段时，请使用现有的已启用课程分类。")
	case !found:
		p.Preview.NewCategory = true
	case !category.Enabled:
		p.issue("category", "同名分类已停用，请调整表格或在分类管理核实。")
	default:
		p.Input.CategoryID = category.ID
		p.CategoryVersion = category.Version
		p.CategoryName = category.Name
		if category.IsCourse {
			prepareImportCourse(&p, row, choice)
		} else if hasCourseFields {
			p.issue("category", "普通分类的课程、课型、教师和资料用途均须留空。")
		}
	}
	return p
}

func prepareImportCourse(p *resourceImportPlanRow, row ResourceImportRow, choice ResourceImportChoice) {
	p.CourseName = importOptionalName(p, "course", row.Course)
	if strings.Trim(row.Course, whitespace) == "" {
		p.issue("course", "课程分类须填写课程名称。")
	}
	p.CourseKey = Fold(p.CourseName)
	importOptionalName(p, "teacher", row.Teacher)
	importRowType(p, strings.Trim(row.CourseType, whitespace), choice.CourseType)
	kind := strings.Trim(row.Kind, whitespace)
	p.Input.ResourceKind = resourceImportLabelCode(resourceImportKinds, kind)
	p.Preview.Kind = p.Input.ResourceKind
	if p.Input.ResourceKind == "" {
		p.Preview.Kind = importPreviewText(kind)
		p.issue("kind", "资料用途仅支持"+strings.Join(ResourceImportKindLabels(), "、")+"。")
	}
}

func importCourseLabel(course entity.LearningCourse) string {
	for _, value := range resourceImportCourseTypes {
		if course.Type == value.Code {
			return course.Name + " · " + value.Text
		}
	}
	return course.Name
}

func matchImportExistingCourse(p *resourceImportPlanRow, choice ResourceImportChoice, courses []entity.LearningCourse) bool {
	var active []entity.LearningCourse
	for _, course := range courses {
		if !course.Enabled || (slices.Contains(courseTypes, p.Preview.CourseType) && course.Type != p.Preview.CourseType) {
			continue
		}
		active = append(active, course)
		p.Preview.CourseOptions = append(p.Preview.CourseOptions, ResourceImportOption{
			ID: course.ID, Label: importCourseLabel(course) + " · " + course.ID,
		})
	}
	if len(active) == 0 {
		field, message := "course", "同名课程已停用，请在课程信息中核实。"
		for _, course := range courses {
			if course.Enabled {
				field, message = "course_type", "已启用同名课程的课型与表格或选择不一致。"
				break
			}
		}
		p.issue(field, message)
		return false
	}
	if choice.CourseID != "" {
		for _, course := range active {
			if course.ID == choice.CourseID {
				setImportCourse(p, course)
				return true
			}
		}
		p.issue("course", "所选课程已不可用或与表格中的课程、课型不匹配。")
		return false
	}
	if len(active) != 1 {
		p.issue("course", "存在多条已启用的同名课程，请选择正式课程。")
		return false
	}
	setImportCourse(p, active[0])
	return true
}

func setImportCourse(p *resourceImportPlanRow, course entity.LearningCourse) {
	p.Input.CourseID = course.ID
	p.CourseVersion = course.Version
	p.Preview.CourseType = course.Type
	p.Preview.MatchedCourse = importCourseLabel(course)
}

func matchImportOffering(p *resourceImportPlanRow, name, selection string, offers []resourceImportOffering) {
	if name == "" {
		if selection != "" {
			p.issue("teacher", "请先在表格填写教师名称。")
		}
		return
	}
	var active []resourceImportOffering
	for _, offering := range offers {
		if !offering.Usable {
			continue
		}
		active = append(active, offering)
		p.Preview.OfferingOptions = append(p.Preview.OfferingOptions, ResourceImportOption{
			ID: offering.ID, Label: offering.TeacherName + " · " + offering.CollegeName + " · " + offering.ID,
		})
	}
	if len(active) == 0 {
		p.issue("teacher", "该课程没有此教师的有效开课，请核实课程、教师及开课状态。")
		return
	}
	if selection != "" {
		for _, offering := range active {
			if offering.ID == selection {
				setImportOffering(p, offering)
				return
			}
		}
		p.issue("teacher", "所选开课已不可用或与表格中的课程、教师不匹配。")
		return
	}
	if len(active) != 1 {
		p.issue("teacher", "存在多条符合的开课，请选择教师及开课。")
		return
	}
	setImportOffering(p, active[0])
}

func setImportOffering(p *resourceImportPlanRow, offering resourceImportOffering) {
	p.Input.OfferingID = offering.ID
	p.OfferingVersion = offering.OfferingVersion
	p.TeacherVersion = offering.TeacherVersion
	p.CollegeVersion = offering.CollegeVersion
	p.Preview.MatchedOffering = offering.TeacherName + " · " + offering.CollegeName
}

const conflictingImportCourseTypes = "\x00"

func planResourceImport(db *gorm.DB, request resourceImportRequest) ([]resourceImportPlanRow, error) {
	catalog, err := loadResourceImportCatalog(db, request.Rows)
	if err != nil {
		return nil, err
	}
	plan := make([]resourceImportPlanRow, 0, len(request.Rows))
	newCourseTypes := make(map[string]string)
	for _, row := range request.Rows {
		p := prepareImportRow(row, request.Choices[row.RowNumber], catalog)
		plan = append(plan, p)
		if p.CourseKey == "" || len(catalog.Courses[p.CourseKey]) != 0 || !slices.Contains(courseTypes, p.Preview.CourseType) {
			continue
		}
		previous := newCourseTypes[p.CourseKey]
		switch {
		case previous == "":
			newCourseTypes[p.CourseKey] = p.Preview.CourseType
		case previous != p.Preview.CourseType:
			newCourseTypes[p.CourseKey] = conflictingImportCourseTypes
		}
	}
	for i := range plan {
		p := &plan[i]
		if p.CourseKey == "" {
			continue
		}
		row := request.Rows[i]
		choice := request.Choices[row.RowNumber]
		if courses := catalog.Courses[p.CourseKey]; len(courses) != 0 {
			if matchImportExistingCourse(p, choice, courses) {
				teacher := Fold(strings.Trim(row.Teacher, whitespace))
				offers := catalog.Offerings[p.Input.CourseID][teacher]
				matchImportOffering(p, p.Preview.Teacher, choice.OfferingID, offers)
			}
			continue
		}
		p.Preview.NewCourse = true
		if choice.CourseID != "" {
			p.issue("course", "所选课程已不存在或名称发生变化，请重新校验。")
		}
		if p.Preview.Teacher != "" || choice.OfferingID != "" {
			p.issue("teacher", "新课程目前没有开课，教师须留空。")
		}
		switch courseType := newCourseTypes[p.CourseKey]; courseType {
		case "":
			p.Preview.NeedsCourseType = true
			p.issue("course_type", "新课程须选择课型。")
		case conflictingImportCourseTypes:
			p.issue("course_type", "同批同名新课程填写了不同的课型，请统一。")
		default:
			p.Preview.CourseType = courseType
		}
	}
	checkResourceImportDuplicates(plan)
	return plan, nil
}

func checkResourceImportDuplicates(plan []resourceImportPlanRow) {
	seen := make(map[[32]byte]int)
	for i := range plan {
		p := &plan[i]
		if len(p.Preview.Issues) != 0 {
			continue
		}
		digest := resourceImportDigest(struct {
			Input       Input
			CategoryKey string
			CourseKey   string
		}{p.Input, p.CategoryKey, p.CourseKey})
		if previous, exists := seen[digest]; exists {
			p.issue("title", fmt.Sprintf("本批资料与第 %d 行完全相同，请删除重复行。", previous))
		} else {
			seen[digest] = p.Preview.RowNumber
		}
	}
}

func resourceImportReady(plan []resourceImportPlanRow) bool {
	return !slices.ContainsFunc(plan, func(p resourceImportPlanRow) bool {
		return len(p.Preview.Issues) != 0
	})
}
