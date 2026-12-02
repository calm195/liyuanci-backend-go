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

func exerciseOfferingComments(t *testing.T, call resourceCall, db *gorm.DB, staff, student, peer, unverified, crisis, peerID string, svc *resourceplaza.Service) {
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
	report := fields{"id": publishedID, "target_kind": entity.LearningOfferingCommentKind,
		"type_code": "synthetic_learning", "description": "隔离举报说明"}
	call("POST", "/reports", student, uuid.NewString(), report, 403)
	caseID := call("POST", "/reports", peer, "same-report", report, 202).Data["id"].(string)
	if dupe := call("POST", "/reports", peer, "other-report-key", report, 202).Data; dupe["id"] != caseID {
		t.Fatal("重复举报生成新记录", dupe)
	}
	detail := call("GET", reportQueue+"/"+caseID, staff, "", nil, 200).Data
	if detail["status"] != "open" || detail["description"] != "隔离举报说明" ||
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
}
