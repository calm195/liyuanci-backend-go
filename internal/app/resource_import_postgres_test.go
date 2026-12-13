package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/xuri/excelize/v2"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

const resourceImportRoute = "/api/v1/admin/resources/import"
const resourceImportSheet = "资料导入"

// TestPostgresResourceImportHTTP 通过应用路由下载并上传模板，在隔离库验证预览与提交的完整链路。
func TestPostgresResourceImportHTTP(t *testing.T) {
	dsn := testconfig.Value("resource_test_dsn")
	if dsn == "" {
		t.Skip("需隔离 PostgreSQL，由 make integration 启用")
	}
	db, _, _ := applicationDatabase(t, dsn)
	d, cfg := dependencies(t)
	d.StudentDB, d.ReviewDB, d.WishDB = db, db, db
	d.Ready = func(context.Context) error { return nil }
	codec, err := securedata.New(local.Keys{Key: bytes.Repeat([]byte{71}, 32), Logger: d.Logger}, d.Logger)
	mustResourceImportTest(t, err)
	d.Codec = codec
	cfg.Resources = &resourceplaza.Config{
		Command: command.Config{Timeout: 8 * time.Second, LockTimeout: time.Second, ReceiptTTL: time.Hour, MaxAttempts: 3},
		Key:     bytes.Repeat([]byte{72}, 32),
	}
	router, err := newServiceRouter(d, cfg)
	mustResourceImportTest(t, err)
	admin := resourceImportTestSession(t, db, "review_operator")
	crisis := resourceImportTestSession(t, db, "crisis_operator")
	student := resourceImportTestSession(t, db, "")
	request := resourceImportTestRequest{t: t, handler: router}

	const enabledCategory = "隔离模板分类"
	const disabledCategory = "隔离停用分类"
	resourceImportTestCategory(t, db, enabledCategory, true)
	resourceImportTestCategory(t, db, disabledCategory, false)
	request.get(resourceImportRoute+"/template", "", http.StatusUnauthorized, nil)
	request.get(resourceImportRoute+"/template", crisis, http.StatusForbidden, nil)
	templateResponse := request.get(resourceImportRoute+"/template", admin, http.StatusOK, nil)
	template := templateResponse.Body.Bytes()
	checkResourceImportTemplate(t, templateResponse, enabledCategory, disabledCategory)

	invalid := fillResourceImportTemplate(t, template, [][]string{
		{"", enabledCategory, "合成简介", "https://example.invalid/invalid"},
	})
	var preview resourceplaza.ResourceImportPreview
	request.upload("preview", admin, "", invalid, nil, http.StatusOK, &preview)
	if len(preview.Rows) != 1 || preview.Rows[0].RowNumber != 2 || len(preview.Rows[0].Issues) == 0 || preview.PreviewToken != "" {
		t.Fatalf("缺标题应在第 2 行返回校验错误且不给提交令牌：%+v", preview)
	}
	assertResourceImportCount(t, db, &entity.ResourceMaterial{}, "1=1", nil, 0)

	const draftTitle = "隔离导入草稿"
	draft := fillResourceImportTemplate(t, template, [][]string{
		{draftTitle, enabledCategory, "合成草稿介绍", "https://example.invalid/draft"},
	})
	request.upload("preview", admin, "", draft, nil, http.StatusOK, &preview)
	if len(preview.Rows) != 1 || preview.PreviewToken == "" || len(preview.Rows[0].Issues) != 0 {
		t.Fatalf("草稿预览不符：%+v", preview)
	}
	assertResourceImportCount(t, db, &entity.ResourceMaterial{}, "title = ?", []any{draftTitle}, 0)
	var draftResult resourceplaza.ResourceImportResult
	request.upload("commit", admin, "resource-import-draft", draft,
		map[string]string{"preview_token": preview.PreviewToken, "mode": "draft"}, http.StatusOK, &draftResult)
	if draftResult.Count != 1 || draftResult.Mode != "draft" || len(draftResult.ResourceIDs) != 1 {
		t.Fatalf("草稿提交回执不符：%+v", draftResult)
	}
	request.get("/api/v1/resources/"+draftResult.ResourceIDs[0], student, http.StatusNotFound, nil)
	assertResourceImportCount(t, db, &entity.ResourceMaterial{}, "id = ? AND status = 'draft'", []any{draftResult.ResourceIDs[0]}, 1)

	verifyPublishedResourceImport(t, request, db, template, admin, student)
}

func verifyPublishedResourceImport(t *testing.T, request resourceImportTestRequest, db *gorm.DB, template []byte, admin, student string) {
	t.Helper()
	const classification = "隔离导入新分类"
	const course = "隔离导入新课程"
	const title = "隔离导入课程笔记"
	const link = "https://example.invalid/notes"
	workbook := fillResourceImportTemplate(t, template, [][]string{
		{"隔离导入公开资料", classification, "合成资料简介", "https://example.invalid/published"},
		nil,
		{title, "课程", "合成课程笔记简介", link, "0007", course, "", "", "笔记"},
	})
	checkResourceImportExtractionCode(t, workbook)
	var preview resourceplaza.ResourceImportPreview
	request.upload("preview", admin, "", workbook, nil, http.StatusOK, &preview)
	if len(preview.Rows) != 2 || !preview.Rows[0].NewCategory || preview.Rows[1].RowNumber != 4 ||
		!preview.Rows[1].NeedsCourseType || preview.PreviewToken != "" {
		t.Fatalf("预览应识别新分类、跳过空行并指出课程类型待选：%+v", preview)
	}
	const selectedCourseType = "professional_required"
	fields := map[string]string{"choices": `[{"row_number":4,"course_type":"` + selectedCourseType + `"}]`}
	request.upload("preview", admin, "", workbook, fields, http.StatusOK, &preview)
	if len(preview.Rows) != 2 || !preview.Rows[1].NewCourse || preview.Rows[1].CourseType != selectedCourseType || preview.PreviewToken == "" {
		t.Fatalf("选定课程类型后应给出可提交预览：%+v", preview)
	}
	assertResourceImportCount(t, db, &entity.ResourceCategory{}, "name = ?", []any{classification}, 0)
	assertResourceImportCount(t, db, &entity.LearningCourse{}, "name = ?", []any{course}, 0)
	assertResourceImportCount(t, db, &entity.ResourceMaterial{}, "1=1", nil, 1)

	fields["preview_token"], fields["mode"] = preview.PreviewToken, "publish"
	const idempotencyKey = "resource-import-publish"
	var result, replay resourceplaza.ResourceImportResult
	request.upload("commit", admin, idempotencyKey, workbook, fields, http.StatusOK, &result)
	request.upload("commit", admin, idempotencyKey, workbook, fields, http.StatusOK, &replay)
	if result.Count != 2 || result.Mode != "publish" || len(result.ResourceIDs) != 2 ||
		replay.Count != result.Count || replay.Mode != result.Mode || !slices.Equal(replay.ResourceIDs, result.ResourceIDs) {
		t.Fatalf("批量上架及同键回执不符：首次 %+v 重放 %+v", result, replay)
	}
	assertResourceImportCount(t, db, &entity.ResourceCategory{}, "name = ? AND enabled", []any{classification}, 1)
	assertResourceImportCount(t, db, &entity.LearningCourse{}, "name = ? AND type = ? AND enabled", []any{course, selectedCourseType}, 1)
	assertResourceImportCount(t, db, &entity.ResourceMaterial{}, "id IN ? AND status = 'published' AND published_at IS NOT NULL", []any{result.ResourceIDs}, 2)
	assertResourceImportCount(t, db, &entity.ResourceMaterial{}, "1=1", nil, 3)

	studentPath := "/api/v1/resources/" + result.ResourceIDs[1]
	var detail struct {
		Title      string `json:"title"`
		CourseName string `json:"course_name"`
		Kind       string `json:"kind"`
		Version    int64  `json:"version"`
	}
	request.get(studentPath, student, http.StatusOK, &detail)
	if detail.Title != title || detail.CourseName != course || detail.Kind != "notes" || detail.Version < 1 {
		t.Fatalf("学生详情未返回已上架的课程资料：%+v", detail)
	}
	var download struct {
		Link string `json:"download_url"`
		Code string `json:"extraction_code"`
	}
	request.get(studentPath+"/download-info?expected_version="+strconv.FormatInt(detail.Version, 10), student, http.StatusOK, &download)
	if download.Link != link || download.Code != "0007" {
		t.Fatalf("已上架资料下载链接或提取码不符：%+v", download)
	}
}

type resourceImportTestRequest struct {
	t       *testing.T
	handler http.Handler
}

func (r resourceImportTestRequest) get(path, token string, want int, output any) *httptest.ResponseRecorder {
	r.t.Helper()
	return r.send(httptest.NewRequest(http.MethodGet, path, nil), token, "", want, output)
}

func (r resourceImportTestRequest) upload(action, token, key string, workbook []byte, fields map[string]string, want int, output any) {
	r.t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", "fixture.xlsx")
	mustResourceImportTest(r.t, err)
	_, err = part.Write(workbook)
	mustResourceImportTest(r.t, err)
	for name, value := range fields {
		mustResourceImportTest(r.t, form.WriteField(name, value))
	}
	mustResourceImportTest(r.t, form.Close())
	req := httptest.NewRequest(http.MethodPost, resourceImportRoute+"/"+action, &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	r.send(req, token, key, want, output)
}

func (r resourceImportTestRequest) send(req *http.Request, token, key string, want int, output any) *httptest.ResponseRecorder {
	r.t.Helper()
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, req)
	if response.Code != want {
		r.t.Fatalf("%s %s 得到 HTTP %d，应为 %d：%s", req.Method, req.URL.Path, response.Code, want, response.Body.String())
	}
	if output != nil {
		var envelope struct {
			Code int             `json:"code"`
			Data json.RawMessage `json:"data"`
		}
		mustResourceImportTest(r.t, json.Unmarshal(response.Body.Bytes(), &envelope))
		if envelope.Code != 0 {
			r.t.Fatalf("HTTP 成功响应的业务码不符：%s", response.Body.String())
		}
		mustResourceImportTest(r.t, json.Unmarshal(envelope.Data, output))
	}
	return response
}

func checkResourceImportTemplate(t *testing.T, response *httptest.ResponseRecorder, enabled, disabled string) {
	t.Helper()
	if response.Header().Get("Content-Type") != "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet" {
		t.Fatalf("模板媒体类型不符：%v", response.Header())
	}
	disposition, params, err := mime.ParseMediaType(response.Header().Get("Content-Disposition"))
	mustResourceImportTest(t, err)
	if disposition != "attachment" || !strings.HasSuffix(params["filename"], ".xlsx") {
		t.Fatalf("应以 .xlsx 附件下载：%v", response.Header())
	}
	book, err := excelize.OpenReader(bytes.NewReader(response.Body.Bytes()))
	mustResourceImportTest(t, err)
	defer book.Close()
	if book.GetSheetName(0) != resourceImportSheet {
		t.Fatalf("首张工作表应为资料导入：%v", book.GetSheetList())
	}
	header, err := book.GetRows(resourceImportSheet)
	mustResourceImportTest(t, err)
	want := []string{"标题", "资料分类", "简介", "下载链接", "提取码", "课程名称", "课程类型", "任课教师", "资料用途"}
	if len(header) != 1 || !slices.Equal(header[0], want) {
		t.Fatalf("首张工作表应仅含指定表头和空白数据行：%v", header)
	}
	var hasEnabled, hasSeeded, hasDisabled bool
	for _, sheet := range book.GetSheetList() {
		rows, err := book.GetRows(sheet)
		mustResourceImportTest(t, err)
		for _, row := range rows {
			hasEnabled = hasEnabled || slices.Contains(row, enabled)
			hasSeeded = hasSeeded || slices.Contains(row, "课程")
			hasDisabled = hasDisabled || slices.Contains(row, disabled)
		}
	}
	if !hasEnabled || !hasSeeded || hasDisabled {
		t.Fatalf("模板选项未使用当前启用分类：新增=%t 内置=%t 停用=%t", hasEnabled, hasSeeded, hasDisabled)
	}

	checkResourceImportDropdowns(t, book)
}

func checkResourceImportDropdowns(t *testing.T, book *excelize.File) {
	t.Helper()
	validations, err := book.GetDataValidations(resourceImportSheet)
	mustResourceImportTest(t, err)
	if len(validations) != 3 {
		t.Fatalf("应提供分类、课程类型和用途三个下拉选项，实际 %d 个", len(validations))
	}
	names := make(map[string]string)
	for _, name := range book.GetDefinedName() {
		names[name.Name] = name.RefersTo
	}
	for _, want := range []struct {
		cells, list, source string
		strict              bool
	}{
		{"B2:B201", "ResourceCategories", "'选项'!$A$2:$A$11", false},
		{"G2:G201", "ResourceCourseTypes", "'选项'!$E$2:$E$4", true},
		{"I2:I201", "ResourceMaterialKinds", "'选项'!$D$2:$D$6", true},
	} {
		index := slices.IndexFunc(validations, func(value *excelize.DataValidation) bool {
			return value.Sqref == want.cells
		})
		if index < 0 {
			t.Fatalf("缺少 %s 下拉校验", want.cells)
		}
		option := validations[index]
		if option.Type != "list" || option.Formula1 != want.list || names[want.list] != want.source ||
			option.ShowDropDown || option.ShowErrorMessage != want.strict || !option.AllowBlank {
			t.Fatalf("%s 下拉选项引用或输入限制不符：%+v 来源=%s", want.cells, option, names[want.list])
		}
		if want.strict && (option.ErrorStyle == nil || *option.ErrorStyle != "stop") {
			t.Fatalf("%s 输入非下拉值时应提示并拒绝", want.cells)
		}
	}
}

func checkResourceImportExtractionCode(t *testing.T, workbook []byte) {
	t.Helper()
	book, err := excelize.OpenReader(bytes.NewReader(workbook))
	mustResourceImportTest(t, err)
	defer book.Close()
	styleID, err := book.GetCellStyle(resourceImportSheet, "E4")
	mustResourceImportTest(t, err)
	style, err := book.GetStyle(styleID)
	mustResourceImportTest(t, err)
	code, err := book.GetCellValue(resourceImportSheet, "E4")
	mustResourceImportTest(t, err)
	if style.NumFmt != 49 || code != "0007" {
		t.Fatalf("提取码单元格应保留文本格式和前导零，格式=%d 值=%q", style.NumFmt, code)
	}
}

func fillResourceImportTemplate(t *testing.T, template []byte, rows [][]string) []byte {
	t.Helper()
	book, err := excelize.OpenReader(bytes.NewReader(template))
	mustResourceImportTest(t, err)
	defer book.Close()
	for i, row := range rows {
		if len(row) == 0 {
			continue
		}
		cell, err := excelize.CoordinatesToCellName(1, i+2)
		mustResourceImportTest(t, err)
		mustResourceImportTest(t, book.SetSheetRow(resourceImportSheet, cell, &row))
	}
	buf, err := book.WriteToBuffer()
	mustResourceImportTest(t, err)
	return buf.Bytes()
}

func resourceImportTestSession(t *testing.T, db *gorm.DB, role string) string {
	t.Helper()
	id, token := uuid.NewString(), uuid.NewString()
	hash := sha256.Sum256([]byte(token))
	session := entity.Session{ID: uuid.NewString(), TokenHash: hash[:], AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}
	if role == "" {
		mustResourceImportTest(t, db.Create(&entity.Account{ID: id, Nickname: "隔离导入读者", Verification: "verified"}).Error)
		session.AccountID = &id
	} else {
		credential := "synthetic-resource-import-" + id
		mustResourceImportTest(t, db.Create(&entity.AdminAccount{ID: id, CredentialRef: &credential}).Error)
		mustResourceImportTest(t, db.Create(&entity.AdminRoleBinding{AdminID: id, Role: role}).Error)
		session.AdminID = &id
	}
	mustResourceImportTest(t, db.Create(&session).Error)
	return token
}

func resourceImportTestCategory(t *testing.T, db *gorm.DB, name string, enabled bool) {
	t.Helper()
	now := time.Now()
	mustResourceImportTest(t, db.Create(&entity.ResourceCategory{
		ID: uuid.NewString(), Name: name, NameKey: resourceplaza.Fold(name), SortOrder: 20, Enabled: enabled,
		Version: 1, CreatedAt: now, UpdatedAt: now,
	}).Error)
}

func assertResourceImportCount(t *testing.T, db *gorm.DB, model any, filter string, args []any, want int64) {
	t.Helper()
	var count int64
	mustResourceImportTest(t, db.Model(model).Where(filter, args...).Count(&count).Error)
	if count != want {
		t.Fatalf("%T (%s) 得到 %d 条，应为 %d 条", model, filter, count, want)
	}
}

func mustResourceImportTest(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
