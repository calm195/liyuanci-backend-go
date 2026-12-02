package resourceplaza_test

import (
	"crypto/sha256"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
)

type resourceResponse struct {
	Code               int                                     `json:"code"`
	Error              string                                  `json:"error_code"`
	Data               map[string]any                          `json:"data"`
	Details            map[string]any                          `json:"details"`
	BlockingReferences *resourceplaza.DirectoryDisableConflict `json:"blocking_references"`
}

type resourceCall func(method, path, token, key string, body any, want int) resourceResponse

// TestPostgresLearningPlatformHTTP 在真实角色和数据库约束下复验开课、专题及按人评价。
func TestPostgresLearningPlatformHTTP(t *testing.T) { runResourceHTTP(t, true, false) }

func exerciseLearningHTTP(t *testing.T, call resourceCall, db *gorm.DB, staff, student, second, unverified, crisis string) {
	t.Helper()
	create := func(kind string, body map[string]any) string {
		body["enabled"] = true
		return call("POST", "/admin/learning/"+kind, staff, uuid.NewString(), body, 201).Data["id"].(string)
	}
	call("GET", "/learning/courses", unverified, "", nil, 403)
	call("GET", "/admin/learning/colleges", crisis, "", nil, 403)
	college := create("colleges", map[string]any{"name": "信息学院"})
	college2 := create("colleges", map[string]any{"name": "理学院"})
	teacher := create("teachers", map[string]any{"name": "林澄", "college_id": college})
	other := create("teachers", map[string]any{"name": "林澄", "college_id": college2})
	course := create("courses", map[string]any{"name": "数据结构", "type": "professional_required"})
	course2 := create("courses", map[string]any{"name": "工程导论", "type": "general_elective"})
	offer := func(courseID, tid string) map[string]any {
		return map[string]any{"course_id": courseID, "teacher_id": tid, "enabled": true, "style": nil,
			"classroom_weeks": 12, "lab_weeks": 0, "grading": map[string]any{"regular": 30, "exam": 50, "paper": 0, "lab": 20}}
	}
	off := create("offerings", offer(course, teacher))
	create("offerings", offer(course, other))
	create("offerings", offer(course2, teacher))
	if r := call("POST", "/admin/learning/offerings", staff, uuid.NewString(), offer(course, teacher), 409); r.BlockingReferences != nil {
		t.Fatal("普通冲突不应包含停用阻断引用", r)
	}
	bad := offer(course, teacher)
	bad["grading"] = map[string]any{"regular": 30, "exam": 50, "paper": 0, "lab": 10}
	call("POST", "/admin/learning/offerings", staff, uuid.NewString(), bad, 400)
	teacherUpdate := map[string]any{"expected_version": 1, "enabled": false, "name": "林澄", "college_id": college}
	call("PUT", "/admin/learning/teachers/"+teacher, crisis, uuid.NewString(), teacherUpdate, 403)
	r := call("PUT", "/admin/learning/teachers/"+teacher, staff, uuid.NewString(), teacherUpdate, 409)
	assertDisableReferences(t, r, 2, "offerings", off, "数据结构 · 林澄")
	collegeUpdate := map[string]any{"expected_version": 1, "enabled": false, "name": "信息学院"}
	r = call("PUT", "/admin/learning/colleges/"+college, staff, uuid.NewString(), collegeUpdate, 409)
	assertDisableReferences(t, r, 1, "teachers", teacher, "林澄")
	page := call("GET", "/admin/learning/courses?teacher_id="+other+"&page=1&limit=10", staff, "", nil, 200).Data
	if len(page["items"].([]any)) != 1 || page["total"] != float64(1) {
		t.Fatalf("教师筛课不对应：%v", page)
	}
	if got := call("GET", "/learning/courses?q=林澄", student, "", nil, 200).Data["items"].([]any); len(got) != 2 {
		t.Fatalf("课程检索未按 ID 去重：%v", got)
	}
	first := call("GET", "/learning/courses?limit=1", student, "", nil, 200).Data
	cursor := first["next_cursor"].(string)
	call("GET", "/learning/courses?limit=1&cursor="+cursor, student, "", nil, 200)
	call("GET", "/learning/courses?limit=1&cursor="+cursor, second, "", nil, 400)
	call("GET", "/learning/courses?limit=1&type=general_elective&cursor="+cursor, student, "", nil, 400)
	if got := call("GET", "/learning/teachers/"+teacher, student, "", nil, 200).Data["courses"].([]any); len(got) != 2 {
		t.Fatalf("教师开课数错误：%v", got)
	}
	courses := call("GET", "/learning/courses/"+course, student, "", nil, 200).Data
	if len(courses["offerings"].([]any)) != 2 {
		t.Fatal("课程教师未完整返回", courses)
	}
	vote := func(actor, key string, style any, version int, want int) map[string]any {
		return call("PUT", "/learning/offerings/"+off+"/style-vote", actor, key, map[string]any{"style": style, "expected_vote_version": version}, want).Data
	}
	if v := vote(student, "vote1", "strict", 0, 200); v["style_summary"].(map[string]any)["strict"] != float64(1) {
		t.Fatal("投票计数错误", v)
	}
	vote(second, "vote2", "relaxed", 0, 200)
	vote(student, "vote3", "balanced", 1, 200)
	vote(student, "stale", "strict", 1, 409)
	cancel := vote(student, "cancel", nil, 2, 200)
	if cancel["my_style"] != nil || cancel["my_style_version"] != float64(3) || cancel["style_summary"].(map[string]any)["relaxed"] != float64(1) {
		t.Fatal("取消后覆盖了他人投票", cancel)
	}
	vote(student, "cancel", nil, 2, 200)
	vote(student, "cancel", "strict", 2, 409)
	exerciseApplicationHTTP(t, call, staff, student, second, crisis, unverified, other)
	// 禁言仍可见原有票数；账号进入注销屏障后，其票立即退出汇总。
	secondHash := sha256.Sum256([]byte(second))
	var secondID string
	if err := db.Model(&entity.Session{}).Select("account_id").Where("token_hash=?", secondHash[:]).Scan(&secondID).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Minute)
	until := now.Add(168 * time.Hour)
	mute := entity.Penalty{ID: uuid.NewString(), AccountID: secondID, Level: "general", ActionKind: "mute", ViolationRef: uuid.NewString(), ContentVersion: 1, StartsAt: now, EndsAt: &until, ReasonRef: uuid.NewString(), SourceKind: "direct"}
	if err := db.Create(&mute).Error; err != nil {
		t.Fatal(err)
	}
	vote(second, "muted", nil, 1, 403)
	for _, v := range call("GET", "/learning/courses/"+course, second, "", nil, 200).Data["offerings"].([]any) {
		row := v.(map[string]any)
		if row["can_vote"] != false {
			t.Fatal("禁言时仍展示可投票动作", row)
		}
	}
	if err := db.Model(&entity.Account{}).Where("id=?", secondID).Update("lifecycle", "deleting").Error; err != nil {
		t.Fatal(err)
	}
	if v := vote(student, "cancel", nil, 2, 200); v["style_summary"].(map[string]any)["relaxed"] != float64(0) {
		t.Fatal("注销投票仍在统计", v)
	}

	entries := call("GET", "/admin/learning/entries?page=1&limit=20", staff, "", nil, 200).Data["items"].([]any)
	if len(entries) != 10 {
		t.Fatalf("初始入口数量错误：%d", len(entries))
	}
	var guide, quick map[string]any
	for _, row := range entries {
		e := row.(map[string]any)
		if e["code"] == "award_eligibility" {
			guide = e
		}
		if e["code"] == "postgrad" {
			quick = e
		}
	}
	categoryIDs := quick["category_ids"].([]any)
	if len(categoryIDs) != 2 {
		t.Fatal("考研保研缺少分类", quick)
	}
	for _, cid := range categoryIDs {
		resource := call("POST", "/admin/resources", staff, uuid.NewString(), map[string]any{
			"title": "分区验收资料", "category_id": cid, "download_url": "https://example.test/entry.pdf",
		}, 201).Data
		call("POST", "/admin/resources/"+resource["id"].(string)+"/publish", staff, uuid.NewString(),
			map[string]any{"expected_version": resource["version"]}, 200)
	}
	quickID := quick["id"].(string)
	quickQuery := "/resources?entry_id=" + quickID
	if got := call("GET", quickQuery, student, "", nil, 200).Data["items"].([]any); len(got) != 2 {
		t.Fatalf("入口没有聚合两个分类：%+v", got)
	}
	if got := call("GET", quickQuery+"&category_id="+categoryIDs[0].(string), student, "", nil, 200).Data["items"].([]any); len(got) != 1 {
		t.Fatalf("入口与所选分类未取交集：%+v", got)
	}
	if got := call("GET", quickQuery+"&q=未命中", student, "", nil, 200).Data["items"].([]any); len(got) != 0 {
		t.Fatalf("入口与关键字未取交集：%+v", got)
	}
	oldCursor := call("GET", quickQuery+"&limit=1", student, "", nil, 200).Data["next_cursor"].(string)
	quick = call("PUT", "/admin/learning/entries/"+quickID, staff, uuid.NewString(), map[string]any{
		"name": quick["name"], "category_ids": categoryIDs[:1], "sort_order": quick["sort_order"],
		"enabled": true, "expected_version": quick["version"], "draft_guide": nil,
	}, 200).Data
	call("GET", quickQuery+"&limit=1&cursor="+oldCursor, student, "", nil, 400)
	exerciseEntryUnbinding(t, call, staff, student, quick)
	id := guide["id"].(string)
	path := "/admin/learning/entries/" + id
	draft := map[string]any{"academic_year": "2026", "audience": "全校", "source": "示例通知", "body": "测试条件", "updated_date": "2026-11-30", "source_url": nil}
	edit := map[string]any{"name": "评优资格", "enabled": true, "sort_order": 1, "category_ids": guide["category_ids"], "draft_guide": draft, "expected_version": 1}
	call("PUT", path, staff, "draft1", edit, 200)
	if row := call("GET", "/learning/entries/"+id, student, "", nil, 200).Data; row["guide"] != nil || row["draft_guide"] != nil {
		t.Fatal("学生可见未发布指南", row)
	}
	call("POST", path+"/publish", staff, "publish", map[string]any{"expected_version": 2}, 200)
	edit["expected_version"] = 3
	edit["category_ids"] = []string{}
	draft["body"] = "未发布修订"
	call("PUT", path, staff, "draft2", edit, 200)
	if row := call("GET", "/learning/entries/"+id, student, "", nil, 200).Data; row["guide"].(map[string]any)["body"] != "测试条件" {
		t.Fatal("草稿覆盖已发布页", row)
	}
	call("POST", path+"/withdraw", staff, "withdraw", map[string]any{"expected_version": 4}, 200)
	if row := call("GET", "/learning/entries/"+id, student, "", nil, 200).Data; row["guide"] != nil {
		t.Fatal("撤下后正文仍可见", row)
	}
	exerciseOfflineLearningBinding(t, call, staff, student, course2, teacher)
	exerciseLearningLoad(t, db, call, student, staff, college, course, teacher, off)
}

func assertDisableReferences(t *testing.T, reply resourceResponse, total int64, kind, id, name string) {
	t.Helper()
	refs := reply.BlockingReferences
	if reply.Error != "STATE_CONFLICT" || refs == nil || refs.Total != total || len(refs.Items) != int(total) {
		t.Fatalf("停用阻断引用总数不符：%+v", refs)
	}
	for _, item := range refs.Items {
		if item.Kind == kind && item.ID == id && item.Name == name {
			return
		}
	}
	t.Fatalf("缺少阻断引用 %s/%s：%+v", kind, id, refs.Items)
}

func exerciseEntryUnbinding(t *testing.T, call resourceCall, staff, student string, entry map[string]any) {
	t.Helper()
	cat := call("POST", "/admin/resource-categories", staff, uuid.NewString(), map[string]any{"name": "待解绑测试"}, 201).Data
	categoryID := cat["id"].(string)
	entryID := entry["id"].(string)
	path := "/admin/learning/entries/" + entryID
	query := "/resources?entry_id=" + entryID
	input := map[string]any{
		"name": entry["name"], "category_ids": []string{categoryID}, "sort_order": entry["sort_order"],
		"enabled": false, "expected_version": entry["version"], "draft_guide": nil,
	}
	entry = call("PUT", path, staff, uuid.NewString(), input, 200).Data
	if r := call("GET", query, student, "", nil, 404); r.Error != "NOT_FOUND" {
		t.Fatal("停用入口的资料查询应标明不存在", r)
	}
	categoryInput := map[string]any{"name": cat["name"], "sort_order": cat["sort_order"], "enabled": false, "expected_version": cat["version"]}
	if r := call("PUT", "/admin/resource-categories/"+categoryID, staff, uuid.NewString(), categoryInput, 409); r.Error != "CATEGORY_IN_USE" {
		t.Fatal("尚有引用时分类应禁止停用", r)
	}
	input["expected_version"], input["category_ids"] = entry["version"], []string{}
	entry = call("PUT", path, staff, uuid.NewString(), input, 200).Data
	if len(entry["category_ids"].([]any)) != 0 {
		t.Fatal("未保存空入口分类集合", entry)
	}
	call("PUT", "/admin/resource-categories/"+categoryID, staff, uuid.NewString(), categoryInput, 200)
	input["enabled"], input["expected_version"] = true, entry["version"]
	call("PUT", path, staff, uuid.NewString(), input, 200)
	if rows := call("GET", query, student, "", nil, 200).Data["items"].([]any); len(rows) != 0 {
		t.Fatal("空映射应返回空结果", rows)
	}
}

func exerciseOfflineLearningBinding(t *testing.T, call resourceCall, staff, student, course, teacher string) {
	t.Helper()
	rows := call("GET", "/admin/learning/offerings?course_id="+course, staff, "", nil, 200).Data["items"].([]any)
	offering := rows[0].(map[string]any)
	off := offering["id"].(string)
	offPath := "/admin/learning/offerings/" + off
	var categoryID string
	for _, raw := range call("GET", "/admin/resource-categories", staff, "", nil, 200).Data["items"].([]any) {
		cat := raw.(map[string]any)
		if cat["is_course"] == true {
			categoryID = cat["id"].(string)
		}
	}
	input := map[string]any{
		"title": "开课讲义", "download_url": "https://example.test/handout.pdf", "description": "初始",
		"category_id": categoryID, "course_id": course, "offering_id": off, "kind": "notes", "extraction_code": nil,
	}
	draftInput := maps.Clone(input)
	draftInput["title"] = "开课草稿"
	draft := call("POST", "/admin/resources", staff, uuid.NewString(), draftInput, 201).Data
	material := call("POST", "/admin/resources", staff, uuid.NewString(), input, 201).Data
	id := material["id"].(string)
	path := "/admin/resources/" + id
	write := func(action string, version any, want int) resourceResponse {
		input := map[string]any{"expected_version": version}
		if action == "offline" {
			input["reason"] = "更新讲义"
		}
		return call("POST", path+"/"+action, staff, uuid.NewString(), input, want)
	}
	material = write("publish", material["version"], 200).Data
	offInput := map[string]any{
		"course_id": course, "teacher_id": teacher, "enabled": false, "expected_version": offering["version"],
		"style": offering["style"], "classroom_weeks": offering["classroom_weeks"],
		"lab_weeks": offering["lab_weeks"], "grading": offering["grading"],
	}
	blocking := call("PUT", offPath, staff, uuid.NewString(), offInput, 409)
	assertDisableReferences(t, blocking, 1, "resources", id, "开课讲义")
	coursePath := "/admin/learning/courses/" + course
	courseInput := map[string]any{"name": "工程导论", "type": "general_elective", "enabled": false, "expected_version": 1}
	blocking = call("PUT", coursePath, staff, uuid.NewString(), courseInput, 409)
	assertDisableReferences(t, blocking, 2, "offerings", off, "工程导论 · 林澄")
	assertDisableReferences(t, blocking, 2, "resources", id, "开课讲义")
	material = write("offline", material["version"], 200).Data
	offering = call("PUT", offPath, staff, uuid.NewString(), offInput, 200).Data
	disabledCourse := call("PUT", coursePath, staff, uuid.NewString(), courseInput, 200).Data
	input["expected_version"] = material["version"]
	input["title"], input["download_url"] = "修订后的开课讲义", "https://example.test/new.pdf"
	material = call("PUT", path+"/content", staff, uuid.NewString(), input, 200).Data
	if material["offering_id"] != off || material["title"] != input["title"] {
		t.Fatal("下架资料修改正文后未保留历史归属", material)
	}
	draftInput["expected_version"], draftInput["description"] = draft["version"], "继续修订草稿"
	draft = call("PUT", "/admin/resources/"+draft["id"].(string)+"/content", staff, uuid.NewString(), draftInput, 200).Data
	if draft["offering_id"] != off || draft["description"] != draftInput["description"] {
		t.Fatal("草稿修改正文后未保留历史归属", draft)
	}
	write("publish", material["version"], 409)
	input["expected_version"], input["offering_id"] = material["version"], nil
	call("PUT", path+"/content", staff, uuid.NewString(), input, 409)
	call("POST", "/admin/resources", staff, uuid.NewString(), map[string]any{
		"title": "另一份讲义", "category_id": categoryID, "course_id": course, "offering_id": off,
		"kind": "notes", "download_url": "https://example.test/another.pdf",
	}, 409)
	courseInput["expected_version"], courseInput["enabled"] = disabledCourse["version"], true
	call("PUT", coursePath, staff, uuid.NewString(), courseInput, 200)
	write("publish", material["version"], 400)
	offInput["expected_version"], offInput["enabled"] = offering["version"], true
	call("PUT", offPath, staff, uuid.NewString(), offInput, 200)
	write("publish", material["version"], 200)
	call("GET", "/resources/"+id, student, "", nil, 200)
}
