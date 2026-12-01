package resourceplaza_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// exerciseCourseCredits 用两套实际协议核验已收录课程的审核、回退、清空和局部写入。
func exerciseCourseCredits(t *testing.T, call, legacy resourceCall, db *gorm.DB, staff, student, peer string) {
	t.Helper()
	type fields = map[string]any
	const coursePath = "/admin/learning/courses"
	const applications = "/learning/applications"
	const queue = "/admin/learning/applications/"
	course := fields{"name": "艺术与生活（隔离）", "type": "general_elective", "enabled": true, "credits": 2, "credit_category": "humanities"}
	id := call("POST", coursePath, staff, uuid.NewString(), course, 201).Data["id"].(string)
	read := func() fields { return call("GET", "/learning/courses/"+id, peer, "", nil, 200).Data }
	legacyCourse := legacy("GET", "/learning/courses/"+id, peer, "", nil, 200).Data
	if _, exists := legacyCourse["credits"]; exists {
		t.Fatal("向严格旧解析器下发了新增键")
	}
	filter := func(q string) int {
		return len(call("GET", "/learning/courses?q=艺术与生活&"+q, peer, "", nil, 200).Data["items"].([]any))
	}
	if filter("credits=2&credit_category=humanities") != 1 || filter("credits=3") != 0 {
		t.Fatal("学分与类别查询不匹配")
	}
	call("GET", "/learning/courses?credits=0", peer, "", nil, 400)
	call("GET", "/learning/courses?type=professional_required&credit_category=arts", peer, "", nil, 400)
	submit := func(changes fields) fields {
		t.Helper()
		body := fields{"type": "course_credit", "expected_course_version": read()["version"], "facts": fields{"course_id": id, "changes": changes}}
		key := uuid.NewString()
		first := call("POST", applications, student, key, body, 201).Data
		if call("POST", applications, student, key, body, 201).Data["id"] != first["id"] {
			t.Fatal("同键重放建了新申请")
		}
		return first
	}
	review := func(i string) fields { return call("GET", queue+i, staff, "", nil, 200).Data }
	approve := func(i string, r fields, code int) fields {
		t.Helper()
		return call("POST", queue+i+"/decision", staff, uuid.NewString(), fields{"action": "apply_credit", "expected_version": r["version"], "review_token": r["review_token"]}, code).Data
	}
	save := func(credits any, category any, typ string) {
		t.Helper()
		course["credits"], course["credit_category"], course["type"], course["expected_version"] = credits, category, typ, read()["version"]
		call("PUT", coursePath+"/"+id, staff, uuid.NewString(), course, 200)
	}
	app := submit(fields{"credits": 3})
	appID := app["id"].(string)
	if read()["credits"] != float64(2) {
		t.Fatal("待审值提前发布")
	}
	call("GET", "/learning/me/applications/"+appID, peer, "", nil, 404)
	legacy("GET", "/learning/me/applications/"+appID, student, "", nil, 409)
	for _, row := range legacy("GET", "/learning/me/applications?limit=100", student, "", nil, 200).Data["items"].([]any) {
		if row.(fields)["type"] == "course_credit" {
			t.Fatal("旧页包含第四类")
		}
	}
	stale := review(appID)
	save(4, "science", "general_elective")
	approve(appID, stale, 409)
	fresh := review(appID)
	changes := fresh["comparisons"].([]any)
	score := changes[0].(fields)
	if score["base"] != float64(2) || score["current"] != float64(4) || score["submitted"] != float64(3) || score["state"] != "changed" || changes[1].(fields)["requested"] != false {
		t.Fatalf("错误的三值对照 %v", changes)
	}
	result := approve(appID, fresh, 200)["result"].(fields)
	if result["outcome"] != "updated" || len(result["applied_fields"].([]any)) != 1 || read()["credit_category"] != "science" || filter("credits=3") != 1 {
		t.Fatal("更正没有仅更新申报字段")
	}

	// 在正式字段已改、申请尚未提交终态的边界制造失败，验证整个写事务能回滚。
	clear := submit(fields{"credit_category": nil})["id"].(string)
	if err := db.Exec(`ALTER TABLE public.learning_applications ADD CONSTRAINT test_block_credit_decision CHECK (id<> '` + clear + `' OR status<>'approved')`).Error; err != nil {
		t.Fatal(err)
	}
	approve(clear, review(clear), 503)
	if read()["credit_category"] != "science" || review(clear)["status"] != "pending" {
		t.Fatal("决定失败后事务留下部分写入")
	}
	if err := db.Exec("ALTER TABLE public.learning_applications DROP CONSTRAINT test_block_credit_decision").Error; err != nil {
		t.Fatal(err)
	}
	approve(clear, review(clear), 200)
	if read()["credit_category"] != nil || read()["credits"] != float64(3) {
		t.Fatal("显式清空未保留另一字段")
	}

	same := submit(fields{"credits": 4})["id"].(string)
	save(4, nil, "general_elective")
	prior := read()["version"]
	result = approve(same, review(same), 200)["result"].(fields)
	if result["outcome"] != "existing" || read()["version"] != prior {
		t.Fatal("已一致申请推进了版本")
	}
	both := submit(fields{"credits": 5, "credit_category": "arts"})["id"].(string)
	save(4, nil, "professional_required")
	actions := review(both)["allowed_actions"].([]any)
	if slices.Contains(actions, any("apply_credit")) {
		t.Fatal("专业课仍能发布通选类别")
	}
	approve(both, review(both), 409)
	if read()["credits"] != float64(4) {
		t.Fatal("不可发布的多字段申请写入了部分学分")
	}
	// 老版只提交旧字段。名称编辑要保留学分，升级后的旧类申请也要剥离新增键。
	legacy("PUT", coursePath+"/"+id, staff, uuid.NewString(), fields{
		"expected_version": read()["version"], "enabled": true, "type": "professional_required", "name": "艺术与生活（隔离）",
	}, 200)
	if read()["credits"] != float64(4) {
		t.Fatal("旧版编辑清除了正式学分")
	}
	newCourse := fields{"type": "course", "facts": fields{"name": "艺术与生活（隔离）", "type": "professional_required", "credits": 1}}
	pending := call("POST", applications, student, uuid.NewString(), newCourse, 201).Data["id"].(string)
	old := legacy("GET", queue+pending, staff, "", nil, 200).Data
	if _, present := old["facts"].(fields)["credits"]; present || slices.Contains(old["allowed_actions"].([]any), any("adopt")) {
		t.Fatal("旧管理端可盲审学分差异")
	}
	detail := review(pending)
	if detail["candidates"].([]any)[0].(fields)["credits"] != float64(4) {
		t.Fatal("同名候选缺正式学分")
	}
	call("POST", queue+pending+"/decision", staff, uuid.NewString(), fields{"action": "adopt", "review_token": detail["review_token"], "expected_version": detail["version"], "target_id": id}, 200)
	if read()["credits"] != float64(4) {
		t.Fatal("同名采用覆盖了正式学分")
	}
	exerciseOfferingAnchor(t, call, legacy, db, id, staff, student)

}

// exerciseOfferingAnchor 用同一课程的同名教师验证原开课定位、重提与选票。
func exerciseOfferingAnchor(t *testing.T, call, legacy resourceCall, db *gorm.DB, courseID, staff, student string) {
	t.Helper()
	type fields = map[string]any
	const staffPath = "/admin/learning/"
	create := func(kind string, body fields) string {
		t.Helper()
		return call("POST", staffPath+kind, staff, uuid.NewString(), body, 201).Data["id"].(string)
	}
	teachers := []string{}
	offerings := []string{}
	for _, name := range []string{"甲学院（隔离）", "乙学院（隔离）"} {
		college := create("colleges", fields{"name": name, "enabled": true})
		teacher := create("teachers", fields{"college_id": college, "name": "同名教师（隔离）", "enabled": true})
		off := create("offerings", fields{"teacher_id": teacher, "course_id": courseID, "enabled": true, "grading": nil, "classroom_weeks": nil, "lab_weeks": nil})
		teachers = append(teachers, teacher)
		offerings = append(offerings, off)
	}
	state := func(index int) fields {
		t.Helper()
		return call("GET", "/learning/offering-context?offering_id="+offerings[index], student, "", nil, 200).Data["offering"].(fields)
	}
	body := func(index int) fields {
		return fields{"type": "offering", "facts": fields{"offering_id": offerings[index], "teacher_id": teachers[index], "course_id": courseID, "lab_weeks": 3}, "expected_offering_version": 1}
	}
	// 历史登记记录来自数据库升级前，所有学生票继续只取独立评价。
	if err := db.Exec("UPDATE public.learning_offerings SET style='strict' WHERE id=?", offerings[0]).Error; err != nil {
		t.Fatal(err)
	}
	if _, exists := state(0)["style"]; exists {
		t.Fatal("新版仍返回运营登记风格")
	}
	legacyRow := legacy("GET", "/learning/offering-context?teacher_id="+teachers[0]+"&course_id="+courseID, student, "", nil, 200).Data["offering"].(fields)
	if style, exists := legacyRow["style"]; !exists || style != nil {
		t.Fatal("旧端缺少空兼容键")
	}
	payload := body(0)
	payload["facts"].(fields)["teacher_id"] = teachers[1]
	call("POST", "/learning/applications", student, uuid.NewString(), payload, 409)
	first := body(0)
	first["vote_choice"] = "balanced"
	first["expected_vote_version"] = 0
	app := call("POST", "/learning/applications", student, uuid.NewString(), first, 201).Data
	if app["facts"].(fields)["offering_id"] != offerings[0] {
		t.Fatal("回执缺少原开课")
	}
	decision := staffPath + "applications/" + app["id"].(string) + "/decision"
	call("POST", decision, staff, uuid.NewString(), fields{"action": "reject", "expected_version": 1, "reason": "请核对实验周数"}, 200)
	other := body(1)
	other["resubmits_id"] = app["id"]
	call("POST", "/learning/applications", student, uuid.NewString(), other, 409)
	// 历史即时选票证明原申请补充的是已有开课；旧版与新版接口均应绑定原组合。
	if err := db.Exec("UPDATE public.learning_applications SET offering_id=NULL, facts=facts-'offering_id' WHERE id=?", app["id"]).Error; err != nil {
		t.Fatal(err)
	}
	original := call("GET", "/learning/me/applications/"+app["id"].(string), student, "", nil, 200).Data
	if original["facts"].(fields)["offering_id"] != offerings[0] {
		t.Fatal("可确定原任课的历史申请未恢复原开课")
	}
	call("POST", "/learning/applications", student, uuid.NewString(), other, 409)
	legacyOther := body(1)
	legacyOther["resubmits_id"] = app["id"]
	delete(legacyOther["facts"].(fields), "offering_id")
	if response := legacy("POST", "/learning/applications", student, uuid.NewString(), legacyOther, 409); response.Details["reason"] != "invalid_resubmission" {
		t.Fatal("历史补充申请换绑后仍可重提", response)
	}
	// 没有随单即时票的旧补充单也有教师和课程快照，不能因缺少开课 ID 而接受其他组合。
	if err := db.Exec("UPDATE public.learning_applications SET vote_state='none',vote_seq=0,vote_choice=NULL WHERE id=?", app["id"]).Error; err != nil {
		t.Fatal(err)
	}
	if response := legacy("POST", "/learning/applications", student, uuid.NewString(), legacyOther, 409); response.Details["reason"] != "invalid_resubmission" {
		t.Fatal("历史记录缺少即时票时未核对原教师和课程", response)
	}
	retry := body(0)
	retry["resubmits_id"] = app["id"]
	next := call("POST", "/learning/applications", student, uuid.NewString(), retry, 201).Data
	path := staffPath + "applications/" + next["id"].(string)
	detail := call("GET", path, staff, "", nil, 200).Data
	call("POST", path+"/decision", staff, uuid.NewString(), fields{"action": "fill", "review_token": detail["review_token"], "expected_version": detail["version"]}, 200)
	left, right := state(0), state(1)
	votes := left["style_summary"].(fields)
	if left["lab_weeks"] != float64(3) || right["lab_weeks"] != nil || left["my_style"] != "balanced" || votes["strict"] != float64(0) || votes["balanced"] != float64(1) {
		t.Fatal("任课补充或选票绑定了错误目标")
	}
}
