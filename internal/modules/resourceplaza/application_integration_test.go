package resourceplaza_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// exerciseApplicationHTTP 用同一开课复验送审、公开、实际选票及重试之间的一致性。
func exerciseApplicationHTTP(t *testing.T, call resourceCall, staff, student, peer, crisis, unverified, teacher string) {
	t.Helper()
	type fields = map[string]any
	const submitPath = "/learning/applications"
	const mine = "/learning/me/applications/"
	const queue = "/admin/learning/applications/"
	course := call("POST", "/admin/learning/courses", staff, uuid.NewString(), fields{
		"name": "申请集成样例", "type": "professional_required", "enabled": true,
	}, 201).Data["id"].(string)
	contextPath := "/learning/offering-context?teacher_id=" + teacher + "&course_id=" + course
	payload := fields{"type": "offering", "expected_offering_version": 0, "vote_choice": "balanced", "facts": fields{
		"teacher_id": teacher, "course_id": course, "classroom_weeks": 12, "grading": fields{"regular": 30, "exam": 50, "paper": 0, "lab": 20},
	}}
	key := uuid.NewString()
	call("POST", submitPath, unverified, key, payload, 403)
	call("GET", "/admin/learning/applications", crisis, "", nil, 403)
	a := call("POST", submitPath, student, key, payload, 201).Data
	id := a["id"].(string)
	if a["vote_state"] != "deferred" || call("POST", submitPath, student, key, payload, 201).Data["id"] != id {
		t.Fatal("延后票或同键重试不符合申请语义")
	}
	call("GET", mine+id, peer, "", nil, 404)
	if call("GET", contextPath, peer, "", nil, 200).Data["offering"] != nil {
		t.Fatal("待审开课提前公开")
	}
	// 第二位学生稍后在已公开的课程中投票并取消，旧申请获批不能恢复该票。
	pending := call("POST", submitPath, peer, uuid.NewString(), payload, 201).Data["id"].(string)
	inspect := func(id string) fields { return call("GET", queue+id, staff, "", nil, 200).Data }
	decision := func(id, key string, body fields, want int) fields {
		return call("POST", queue+id+"/decision", staff, key, body, want).Data
	}
	oldReview := inspect(pending)
	detail := inspect(id)
	if _, ok := detail["vote_choice"]; ok {
		t.Fatal("审核详情包含私人选票")
	}
	command := fields{"action": "create", "expected_version": detail["version"], "review_token": detail["review_token"]}
	decideKey := uuid.NewString()
	decision(id, decideKey, command, 200)
	decision(id, decideKey, command, 200)
	decision(id, uuid.NewString(), fields{"action": "reject", "expected_version": 1, "reason": "另一位已处理"}, 409)
	record := func(actor string) fields {
		t.Helper()
		return call("GET", contextPath, actor, "", nil, 200).Data["offering"].(map[string]any)
	}
	o := record(student)
	offID := o["id"].(string)
	if o["style"] != nil || o["my_style"] != "balanced" || o["lab_weeks"] != nil ||
		o["classroom_weeks"] != float64(12) || o["style_summary"].(fields)["balanced"] != float64(1) {
		t.Fatal("新开课投影错误", o)
	}
	cancelPath := "/learning/offerings/" + offID + "/style-vote"
	for version, style := range []any{"relaxed", nil} {
		call("PUT", cancelPath, peer, uuid.NewString(), fields{"expected_vote_version": version, "style": style}, 200)
	}
	adopt := fields{"action": "adopt", "expected_version": 1, "review_token": oldReview["review_token"], "target_id": offID}
	decision(pending, uuid.NewString(), adopt, 409)
	adopt["review_token"] = inspect(pending)["review_token"]
	decision(pending, uuid.NewString(), adopt, 200)
	if call("GET", mine+pending, peer, "", nil, 200).Data["vote_state"] != "superseded" || record(peer)["my_style"] != nil {
		t.Fatal("审批覆盖了本人更新的取消操作")
	}
	supplement := fields{"type": "offering", "expected_offering_version": o["version"], "expected_vote_version": o["my_style_version"], "vote_choice": "strict", "facts": fields{"course_id": course, "teacher_id": teacher, "lab_weeks": 0}}
	s := call("POST", submitPath, student, uuid.NewString(), supplement, 201).Data
	if s["vote_state"] != "applied" || record(student)["my_style"] != "strict" || record(student)["lab_weeks"] != nil {
		t.Fatal("补齐申请的即时票或待审字段错误", s)
	}
	sid := s["id"].(string)
	decision(sid, uuid.NewString(), fields{"action": "reject", "expected_version": 1, "reason": "请核实实验安排"}, 200)
	if record(student)["my_style"] != "strict" {
		t.Fatal("驳回教学事实撤回了即时票")
	}
	delete(supplement, "vote_choice")
	delete(supplement, "expected_vote_version")
	supplement["resubmits_id"] = sid
	resubmitted := call("POST", submitPath, student, uuid.NewString(), supplement, 201).Data["id"].(string)
	review := inspect(resubmitted)
	decision(resubmitted, uuid.NewString(), fields{"action": "fill", "expected_version": review["version"], "review_token": review["review_token"]}, 200)
	if got := record(student); got["id"] != offID || got["lab_weeks"] != float64(0) || got["classroom_weeks"] != float64(12) || got["my_style"] != "strict" {
		t.Fatal("补齐丢失原开课字段或有效零值", got)
	}

	exerciseCatalogApplications(t, call, staff, student, peer)
}

func exerciseCatalogApplications(t *testing.T, call resourceCall, staff, student, peer string) {
	t.Helper()
	type fields = map[string]any
	const queue = "/admin/learning/applications/"
	college := call("POST", "/admin/learning/colleges", staff, uuid.NewString(), fields{"name": "申请测试学院", "enabled": true}, 201).Data["id"].(string)
	review := func(id string) fields { return call("GET", queue+id, staff, "", nil, 200).Data }
	create := func(id string, review fields, want int) fields {
		return call("POST", queue+id+"/decision", staff, uuid.NewString(), fields{"action": "create", "expected_version": review["version"], "review_token": review["review_token"]}, want).Data
	}
	body := fields{"type": "teacher", "facts": fields{"name": "余晴", "college_id": college}, "note": "校内目录核对"}
	send := func(actor string, in fields) string {
		return call("POST", "/learning/applications", actor, uuid.NewString(), in, 201).Data["id"].(string)
	}
	first, second := send(student, body), send(peer, body)
	before := review(second)
	published := create(first, review(first), 200)["result"].(fields)["target_id"].(string)
	create(second, before, 409)
	current := review(second)
	adopt := fields{"action": "adopt", "expected_version": current["version"], "review_token": current["review_token"], "target_id": published}
	call("POST", queue+second+"/decision", staff, uuid.NewString(), adopt, 200)
	if got := call("GET", "/learning/teachers/"+published, student, "", nil, 200).Data; got["name"] != "余晴" || got["college_id"] != college {
		t.Fatal("采纳同名教师未定位同一档案", got)
	}
	course := send(student, fields{"type": "course", "facts": fields{"name": "人机交互设计", "type": "professional_elective"}})
	cid := create(course, review(course), 200)["result"].(fields)["target_id"].(string)
	if rows := call("GET", "/learning/courses/"+cid, peer, "", nil, 200).Data["offerings"].([]any); len(rows) != 0 {
		t.Fatal("独立课程申请不应创建任课关系")
	}

	blocked := call("POST", "/learning/applications", student, uuid.NewString(), fields{"type": "course", "facts": fields{"name": "隔离文本拦截样例", "type": "professional_elective"}}, 409)
	if blocked.Details["reason"] != "unsafe_text" {
		t.Fatal("申请人应在提交时收到明确文本退回原因", blocked)
	}
}

// exerciseApplicationNameChecks 模拟申请人离开后微信访问窗口关闭，验证当时结论、
// 当前词库、历史原文与原键重试。测试的微信响应和账号均为合成数据。
func exerciseApplicationNameChecks(t *testing.T, call resourceCall, db *gorm.DB, codec *securedata.Codec, expire func(bool), staff, student string) {
	t.Helper()
	type fields = map[string]any
	const submit = "/learning/applications"
	const queue = "/admin/learning/applications/"
	course := func(name string) fields {
		return fields{"type": "course", "facts": fields{"name": name, "type": "general_elective"}}
	}
	submitName := func(name string) string {
		return call("POST", submit, student, uuid.NewString(), course(name), 201).Data["id"].(string)
	}
	decide := func(id, action string, want int) resourceResponse {
		row := call("GET", queue+id, staff, "", nil, 200).Data
		return call("POST", queue+id+"/decision", staff, uuid.NewString(), fields{
			"expected_version": row["version"], "review_token": row["review_token"], "action": action,
		}, want)
	}
	key := uuid.NewString()
	body := course("隔离隔日审核课程")
	id := call("POST", submit, student, key, body, 201).Data["id"].(string)
	manual := submitName("隔离过窗前需人工复核")
	rulesChanged := submitName("隔离审核时词库变更")
	// 用同一申请 ID 加密旧格式的源文，模拟升级前没有任何微信结论的待审单。
	oldName := "隔离旧版待审原文"
	legacy := submitName(oldName)
	plain, err := json.Marshal(fields{"name": oldName})
	if err != nil {
		t.Fatal(err)
	}
	env, err := codec.Encrypt(t.Context(), securedata.Binding{Purpose: "learning_application_source", ObjectID: legacy, Version: 1}, plain)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Exec("UPDATE public.learning_applications SET source_cipher=?::jsonb WHERE id=?", string(raw), legacy).Error; err != nil {
		t.Fatal(err)
	}
	expire(true)
	defer expire(false)
	if got := call("POST", submit, student, key, body, 201).Data["id"]; got != id {
		t.Fatal("访问过期后同键重试创建了新申请", got)
	}
	call("POST", submit, student, uuid.NewString(), course("隔离过窗新申请"), 503)
	decide(id, "create", 200)
	decide(manual, "create", 409)
	decide(manual, "approve_text", 200)
	decide(manual, "create", 200)
	if result := decide(rulesChanged, "create", 409); result.Details["reason"] != "unsafe_text" {
		t.Fatal("当时通过的原文仍须复核最新词库", result)
	}
	if result := decide(legacy, "create", 409); result.Details["reason"] != "applicant_visit_required" {
		t.Fatal("未检测的旧原文需要申请人访问后再审核", result)
	}
	expire(false)
	decide(legacy, "create", 200)
}

// exerciseApplicationBoundaries 覆盖真实事务边界、密文、人工复核门禁与岗位并发。
func exerciseApplicationBoundaries(t *testing.T, call resourceCall, db *gorm.DB, base, staff, otherStaff, student, account string) {
	t.Helper()
	type fields = map[string]any
	const queue = "/admin/learning/applications/"
	const submit = "/learning/applications"
	send := func(in fields) string {
		t.Helper()
		return call("POST", submit, student, uuid.NewString(), in, 201).Data["id"].(string)
	}
	review := func(id string) fields { t.Helper(); return call("GET", queue+id, staff, "", nil, 200).Data }
	command := func(row fields, action string) fields {
		return fields{"action": action, "expected_version": row["version"], "review_token": row["review_token"]}
	}
	decide := func(id, key string, d fields, want int) fields {
		t.Helper()
		return call("POST", queue+id+"/decision", staff, key, d, want).Data
	}
	courseApp := func(name string) string {
		return send(fields{"type": "course", "facts": fields{"name": name, "type": "general_elective"}, "note": "核对说明密文样例"})
	}
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	manual := courseApp("隔离微信复核课程")
	var stored string
	must(db.Raw("SELECT row_to_json(a)::text FROM public.learning_applications a WHERE id=?", manual).Scan(&stored).Error)
	if strings.Contains(stored, "隔离微信复核课程") || strings.Contains(stored, "核对说明密文样例") {
		t.Fatal("数据库中存在未加密申请原文")
	}
	hits := call("GET", "/admin/learning/applications?q="+url.QueryEscape("微信复核课"), staff, "", nil, 200).Data
	if hits["total"] != float64(1) || hits["items"].([]any)[0].(fields)["id"] != manual || hits["items"].([]any)[0].(fields)["note"] != nil {
		t.Fatal("授权检索密文名称或列表信息最小化错误", hits)
	}
	before := review(manual)
	decide(manual, uuid.NewString(), command(before, "create"), 409)
	required := review(manual)
	if before["text_review_state"] != "required" || required["status"] != "pending" || required["version"] != before["version"] {
		t.Fatal("提交时应已锁定需要人工复核的名称", required)
	}
	key := uuid.NewString()
	confirm := command(required, "approve_text")
	first := decide(manual, key, confirm, 200)
	replayed := decide(manual, key, confirm, 200)
	if first["status"] != "pending" || first["text_review_state"] != "approved" || first["version"] != replayed["version"] {
		t.Fatal("文本确认提前发布或幂等失效", first, replayed)
	}
	granted := decide(manual, uuid.NewString(), command(first, "create"), 200)
	if granted["status"] != "approved" {
		t.Fatal("合规人工复核后不能建档", granted)
	}
	for _, item := range []struct {
		name   string
		status int
	}{{"隔离本地风险课程", 409}, {"隔离检测依赖不可用", 503}} {
		key := uuid.NewString()
		call("POST", submit, student, key, fields{"type": "course", "facts": fields{"name": item.name, "type": "general_elective"}}, item.status)
		digest := sha256.Sum256([]byte(key))
		var n int64
		must(db.Table("public.learning_applications").Where("submit_key=?", digest[:]).Count(&n).Error)
		if n != 0 {
			t.Fatal("名称被阻断或检测不可用时不应留下申请")
		}
	}
	// 两个独立后台会话同时提交相反结论。在收齐两个 HTTP 响应后再作断言。
	concurrent := courseApp("跨岗位并发审核样例")
	r := review(concurrent)
	create := command(r, "create")
	reject := fields{"action": "reject", "expected_version": r["version"], "reason": "同单并发判定"}
	start := make(chan struct{})
	done := make(chan int, 2)
	for i, body := range []fields{create, reject} {
		wire, e := json.Marshal(body)
		must(e)
		req, e := http.NewRequest("POST", base+"/api/v1"+queue+concurrent+"/decision", bytes.NewReader(wire))
		must(e)
		req.Header.Set("Authorization", "Bearer "+[]string{staff, otherStaff}[i])
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", uuid.NewString())
		go func() {
			<-start
			res, e := http.DefaultClient.Do(req)
			if e != nil {
				done <- 0
				return
			}
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
			done <- res.StatusCode
		}()
	}
	close(start)
	codes := []int{<-done, <-done}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{200, 409}) {
		t.Fatal("并发审核响应异常", codes)
	}
	var n int64
	must(db.Raw("SELECT count(*) FROM public.resource_audits WHERE target_id=? AND operation IN ('learning.application.create','learning.application.reject')", concurrent).Scan(&n).Error)
	if n != 1 || review(concurrent)["status"] == "pending" {
		t.Fatal("并发决定未能唯一落库", n)
	}
	// 在目录、票及申请更新后注入用于本测试的审计写入失败，确保前序修改全部回滚。
	dir := func(kind string, body fields) string {
		body["enabled"] = true
		return call("POST", "/admin/learning/"+kind, staff, uuid.NewString(), body, 201).Data["id"].(string)
	}
	college := dir("colleges", fields{"name": "回滚学院"})
	teacher := dir("teachers", fields{"name": "回滚测试", "college_id": college})
	course := dir("courses", fields{"name": "回滚用课程", "type": "general_elective"})
	id := send(fields{"type": "offering", "expected_offering_version": 0, "vote_choice": "relaxed", "facts": fields{"teacher_id": teacher, "course_id": course, "lab_weeks": 0}})
	failedCommand := command(review(id), "create")
	if _, e := uuid.Parse(id); e != nil {
		t.Fatal(e)
	}
	must(db.Exec(fmt.Sprintf("ALTER TABLE public.resource_audits ADD CONSTRAINT inject_learning_audit_failure CHECK (target_id<>'%s'::uuid)", id)).Error)
	decide(id, uuid.NewString(), failedCommand, 503)
	must(db.Exec("ALTER TABLE public.resource_audits DROP CONSTRAINT inject_learning_audit_failure").Error)
	must(db.Raw("SELECT count(*) FROM public.learning_offerings WHERE teacher_id=? AND course_id=?", teacher, course).Scan(&n).Error)
	if n != 0 || review(id)["status"] != "pending" {
		t.Fatal("审计失败后正式数据部分生效")
	}
	must(db.Exec("UPDATE public.accounts SET verification='unverified' WHERE id=?", account).Error)
	decide(id, uuid.NewString(), failedCommand, 409)
	must(db.Exec("UPDATE public.accounts SET verification='verified',lifecycle='deleting' WHERE id=?", account).Error)
	call("GET", queue+id, staff, "", nil, 404)
	decide(id, uuid.NewString(), fields{"action": "reject", "expected_version": 1, "reason": "旧页面"}, 404)
}
