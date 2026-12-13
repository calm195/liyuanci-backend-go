package resourceplaza_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
)

// TestPostgresLearningOfferingComments 用真实数据库和 HTTP 验证发评、治理、状态隔离及并发。
func TestPostgresLearningOfferingComments(t *testing.T) { runResourceHTTP(t, true, true) }

func exerciseOfferingComments(t *testing.T, call resourceCall, db *gorm.DB, staff, student, peer, unverified, crisis, staffID, peerID string, svc *resourceplaza.Service) {
	t.Helper()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	type fields map[string]any
	add := func(kind string, body fields) string {
		t.Helper()
		body["enabled"] = true
		return call("POST", "/admin/learning/"+kind, staff, uuid.NewString(), body, 201).Data["id"].(string)
	}
	college := add("colleges", fields{"name": "评论用学院"})
	course := add("courses", fields{"name": "评论用课程", "type": "general_elective"})
	teacher := add("teachers", fields{"name": "严老师", "college_id": college})
	other := add("teachers", fields{"name": "秦老师", "college_id": college})
	addOffering := func(teacher string) string {
		return add("offerings", fields{"course_id": course, "teacher_id": teacher,
			"style": nil, "classroom_weeks": nil, "lab_weeks": nil, "grading": nil})
	}
	offering, isolated := addOffering(teacher), addOffering(other)
	feed := "/learning/offerings/" + offering + "/comments"
	approval := "/admin/learning/comments"
	reportQueue := "/admin/learning/comment-reports"
	against := func(id string) string { return "/me/learning-comments/" + id + "/withdraw" }
	post := func(actor, body string, code int) resourceResponse {
		t.Helper()
		return call("POST", feed, actor, uuid.NewString(), fields{"body": body}, code)
	}
	total := func(actor string, want int) map[string]any {
		t.Helper()
		page := call("GET", feed, actor, "", nil, 200).Data
		if page["total"] != float64(want) {
			t.Fatalf("公开计数期望 %d，得到 %v", want, page)
		}
		return page
	}
	call("GET", feed, unverified, "", nil, 403)
	call("GET", approval, crisis, "", nil, 403)
	call("GET", reportQueue, crisis, "", nil, 200)
	post(student, strings.Repeat("鱼", 501), 400)
	if r := post(student, "隔离文本拦截样例", 409); r.Error != "CONTENT_VIOLATION" {
		t.Fatal("文本违规未独立报告", r)
	}
	post(student, "隔离检测依赖不可用", 503)
	pending := post(student, "提交人工复核的授课体验", 201).Data
	firstID := pending["id"].(string)
	if pending["status"] != "pending" || total(peer, 0)["my_comment"] != nil || total(student, 0)["can_withdraw"] != true {
		t.Fatal("待审回执和可见性不一致", pending)
	}
	if len(call("GET", approval+"?status=pending", staff, "", nil, 200).Data["items"].([]any)) != 1 {
		t.Fatal("待复核队列缺少评论")
	}
	call("POST", against(firstID), peer, uuid.NewString(), fields{"expected_version": 1}, 404)
	call("POST", against(firstID), student, uuid.NewString(), fields{"expected_version": 1}, 200)
	call("POST", approval+"/"+firstID+"/decision", staff, uuid.NewString(), fields{"decision": "approved", "expected_version": 1}, 409)
	total(peer, 0)

	queue := make(chan error, 2)
	for range 2 {
		go func() {
			_, e := svc.SubmitComment(context.Background(), student, "isolated", uuid.NewString(), offering,
				resourceplaza.CommentInput{Body: "同时发表的授课体验"})
			queue <- e
		}()
	}
	succeeded, conflicted := 0, 0
	for range 2 {
		e := <-queue
		switch {
		case e == nil:
			succeeded++
		case errors.Is(e, command.ErrConflict):
			conflicted++
		default:
			t.Fatal("并发提交返回非预期错误", e)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatal("并发提交未使用单一活跃名额", succeeded, conflicted)
	}
	page := total(peer, 1)
	item := page["items"].([]any)[0].(map[string]any)
	publishedID := item["id"].(string)
	if item["is_mine"] != false || len(item) != 5 || item["can_report"] != true {
		t.Fatal("匿名公开投影异常", item)
	}
	isolatedFeed := "/learning/offerings/" + isolated + "/comments"
	if other := call("GET", isolatedFeed, peer, "", nil, 200).Data; other["total"] != float64(0) {
		t.Fatal("不同任课记录串评论", other)
	}
	must(db.Create(&entity.ReportType{Code: "synthetic_learning", Label: "测试举报", Published: true}).Error)
	must(db.Create(&entity.ReportType{Scope: entity.LearningOfferingCommentKind, Code: "course_test", Label: "课程测试", Published: true}).Error)
	readTypes := call("GET", "/report-types?target_kind=learning_offering_comment", peer, "", nil, 200).Data["items"].([]any)
	if len(readTypes) != 1 || readTypes[0].(map[string]any)["code"] != "course_test" {
		t.Fatal("课程读取混入其他场景", readTypes)
	}
	for _, item := range call("GET", "/report-types", peer, "", nil, 200).Data["items"].([]any) {
		if item.(map[string]any)["code"] == "course_test" {
			t.Fatal("通用读取出现课程原因")
		}
	}
	call("GET", "/report-types?target_kind=unknown", peer, "", nil, 400)
	report := fields{"id": publishedID, "target_kind": entity.LearningOfferingCommentKind,
		"type_code": "synthetic_learning", "description": "隔离举报说明"}
	call("POST", "/reports", student, uuid.NewString(), report, 403)
	must(db.Exec("UPDATE public.display_dictionaries SET strict_course_reports=true WHERE id=1").Error)
	call("POST", "/reports", peer, uuid.NewString(), report, 409)
	must(db.Exec("UPDATE public.display_dictionaries SET strict_course_reports=false WHERE id=1").Error)
	report["reason_scope"] = entity.LearningOfferingCommentKind
	call("POST", "/reports", peer, uuid.NewString(), report, 400)
	report["type_code"] = "course_test"
	must(db.Exec("UPDATE public.report_types SET published=false WHERE code='course_test'").Error)
	call("POST", "/reports", peer, uuid.NewString(), report, 400)
	must(db.Exec("UPDATE public.report_types SET published=true WHERE code='course_test'").Error)
	caseID := call("POST", "/reports", peer, "same-report", report, 202).Data["id"].(string)
	must(db.Exec("UPDATE public.report_types SET published=false WHERE code='course_test'").Error)
	if replay := call("POST", "/reports", peer, "same-report", report, 202).Data; replay["id"] != caseID {
		t.Fatal("类型停用后无法核实已受理举报")
	}
	must(db.Exec("UPDATE public.report_types SET published=true WHERE code='course_test'").Error)
	if dupe := call("POST", "/reports", peer, "other-report-key", report, 202).Data; dupe["id"] != caseID {
		t.Fatal("重复举报生成新记录", dupe)
	}
	detail := call("GET", reportQueue+"/"+caseID, staff, "", nil, 200).Data
	if detail["status"] != "open" || detail["description"] != "隔离举报说明" || detail["type_label"] != "课程测试" ||
		detail["comment"].(map[string]any)["teacher_name"] != "严老师" {
		t.Fatal("举报详情未保留案件上下文", detail)
	}
	decision := fields{"decision": "offline", "reason": "合成下架原因", "expected_version": 1, "content_version": 1}
	call("POST", reportQueue+"/"+caseID+"/decision", staff, uuid.NewString(), decision, 200)
	call("POST", reportQueue+"/"+caseID+"/decision", staff, uuid.NewString(), decision, 409)
	total(peer, 0)
	if mine := total(student, 0)["my_comment"].(map[string]any); mine["status"] != "removed" || mine["body"] != "" {
		t.Fatal("被下架内容不应重现于本人回执", mine)
	}

	pending = post(peer, "提交人工复核的授课体验", 201).Data
	id := pending["id"].(string)
	now := time.Now().UTC().Add(-time.Minute)
	until := now.Add(168 * time.Hour)
	must(db.Create(&entity.Penalty{ID: uuid.NewString(), AccountID: peerID, Level: "general", ActionKind: "mute",
		ViolationRef: uuid.NewString(), ContentVersion: 1, StartsAt: now, EndsAt: &until,
		ReasonRef: uuid.NewString(), SourceKind: "direct"}).Error)
	post(peer, "禁言仍不得发评", 403)
	call("POST", approval+"/"+id+"/decision", staff, uuid.NewString(), fields{"decision": "approved", "expected_version": 1}, 409)
	call("POST", against(id), peer, "withdraw-muted", fields{"expected_version": 1}, 200)
	call("POST", against(id), peer, "withdraw-muted", fields{"expected_version": 1}, 200)
	total(student, 0)
	must(db.Exec("UPDATE public.learning_offerings SET enabled=false WHERE id=?", offering).Error)
	call("GET", feed, student, "", nil, 404)
	post(student, "失效任课不得发表", 404)
	// 用独立任课验证回放，避免污染上方的公开计数和举报样本。
	for _, decision := range []string{"approved", "rejected"} {
		replayTeacher := add("teachers", fields{"name": "审核回放" + decision, "college_id": college})
		replayFeed := "/learning/offerings/" + addOffering(replayTeacher) + "/comments"
		comment := call("POST", replayFeed, student, uuid.NewString(), fields{"body": "提交人工复核的授课体验"}, 201).Data
		target := comment["id"].(string)
		endpoint := approval + "/" + target + "/decision"
		key := uuid.NewString()
		input := fields{"expected_version": 1, "reason": "审核回执验证", "decision": decision}
		call("POST", endpoint, staff, key, input, 200)
		confirmed := call("POST", endpoint, staff, key, input, 200).Data
		status := decision
		if decision == "approved" {
			status = "published"
		}
		if confirmed["id"] != target || confirmed["version"] != float64(2) || confirmed["status"] != status {
			t.Fatal("评论核实未返回对应案件与待核实决定", confirmed)
		}
		call("POST", endpoint, staff, key, fields{"expected_version": 1, "reason": "另一份原请求正文", "decision": decision}, 409)
		call("POST", endpoint, crisis, key, input, 403)
		must(db.Delete(&entity.AdminRoleBinding{}, "admin_id=? AND role=?", staffID, "review_operator").Error)
		call("POST", endpoint, staff, key, input, 403)
		must(db.Create(&entity.AdminRoleBinding{AdminID: staffID, Role: "review_operator"}).Error)
		var audits int64
		must(db.Model(&entity.ResourceAudit{}).Where("target_id=? AND operation=?", target, "learning.comment."+decision).Count(&audits).Error)
		if audits != 1 {
			t.Fatalf("评论审核回放写入 %d 条审计，预期一条", audits)
		}
	}
}
