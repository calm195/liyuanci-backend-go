package moderation_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/modules/privacy"
)

// verifyAccountContributions 将同一课程、同一活动的两位学生放入同一组，覆盖举报和普通审计的反向关联。
func verifyAccountContributions(t *testing.T, db *gorm.DB, service *privacy.Service, staff string, student func() (string, string)) {
	t.Helper()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(model any, condition string, value any, want int64) {
		t.Helper()
		var n int64
		must(db.Model(model).Where(condition, value).Count(&n).Error)
		if n != want {
			t.Fatalf("%T 残留数量 %d，期望 %d", model, n, want)
		}
	}
	now := time.Now()
	owner, token := student()
	peer, _ := student()
	course, event := uuid.NewString(), uuid.NewString()
	must(db.Create(&entity.LearningCourse{
		ID: course, Name: "无任课教师的合成课程", Type: "general_elective", Enabled: true, Version: 1,
	}).Error)
	must(db.Create(&entity.CollectionEvent{
		ID: event, Title: "合成征集", Intro: "合成征集活动", Mode: "internal", Published: true, Version: 1,
		OpensAt: now.Add(-time.Hour), ClosesAt: now.Add(time.Hour),
	}).Error)
	receipt := func(kind, actor, path, result string) {
		key := sha256.Sum256([]byte(result + path))
		must(db.Create(&entity.CommandReceipt{
			ActorKind: kind, ActorID: actor, CommandKind: path, KeyHash: key[:], RequestHash: key[:],
			ResultRef: result, ExpiresAt: now.Add(time.Hour),
		}).Error)
	}
	comment := func(author, status, registry string) string {
		id := uuid.NewString()
		row := entity.LearningCourseComment{
			ID: id, CourseID: course, AuthorID: author, Status: status, Version: 1, CreatedAt: now,
			BodyCipher: json.RawMessage(`{"synthetic":"cipher"}`),
		}
		if status != "pending" {
			row.PublishedAt = &now
		}
		must(db.Create(&row).Error)
		must(db.Create(&entity.ContentRegistry{
			ID: id, Kind: entity.LearningCourseCommentKind, EntityID: id, AuthorID: author, ContentVersion: 1,
			Status: registry, SchoolDetectionVersion: "learning_comment_policy", SchoolDetectionState: "pending",
		}).Error)
		receipt("student", author, "POST /api/v1/learning/courses/"+course+"/comments", id)
		return id
	}
	removed := comment(owner, "removed", "obsolete")
	pending := comment(owner, "pending", "human_required")
	shared := comment(peer, "published", "approved")
	report := uuid.NewString()
	reason := "合成下架理由"
	must(db.Create(&entity.Report{
		ID: report, ReporterID: peer, TargetKind: entity.LearningCourseCommentKind, TargetID: removed, ContentID: &removed,
		TypeCode: "synthetic", Status: "resolved", HandlerID: &staff, DecisionReason: &reason, Version: 2,
	}).Error)
	receipt("student", peer, "POST /api/v1/learning/course-comments/"+removed+"/reports", report)
	for _, target := range []string{report, removed, shared} {
		action := "learning.comment.offline"
		if target == shared {
			action = "learning.comment.publish"
		}
		must(db.Create(&entity.ResourceAudit{
			ID: uuid.NewString(), ActorID: staff, TargetID: target, Operation: action, Version: 2, CreatedAt: now,
		}).Error)
		must(db.Create(&entity.AccessAudit{
			ID: uuid.NewString(), ActorID: staff, SubjectRef: target, Purpose: "learning.comment.read", At: now, Outcome: "allowed",
		}).Error)
	}
	submit := func(author string) string {
		id := uuid.NewString()
		must(db.Create(&entity.CollectionSubmission{
			ID: id, EventID: event, AccountID: author, ReceiptNo: uuid.NewString(), AcceptedAt: now, EventTitleAtAccept: "合成征集",
			Title: "合成投稿", Body: "用于注销隔离测试的合成正文", Status: "accepted", Version: 2,
		}).Error)
		must(db.Create(&entity.CollectionSubmissionAction{
			ID: uuid.NewString(), SubmissionID: id, AdminID: staff, FromStatus: "pending", ToStatus: "accepted", Version: 2, ChangedAt: now,
		}).Error)
		receipt("student", author, "POST /api/v1/events/"+event+"/submissions", id)
		receipt("admin", staff, "PATCH /api/v1/admin/events/"+event+"/submissions/"+id, id)
		return id
	}
	ownEntry, peerEntry := submit(owner), submit(peer)
	accepted, e := service.Request(ctx, token, uuid.NewString(), "contributions", privacy.DeletionInput{
		Confirmation: "delete_account", ExpectedVersion: 1,
	})
	must(e)
	check(&entity.ContentRegistry{}, "author_id=? AND status='cancelled'", owner, 2)
	check(&entity.Account{}, "id=? AND lifecycle='deleting'", owner, 1)
	check(&entity.Account{}, "id=? AND lifecycle='active'", peer, 1)
	processed, e := service.ProcessNext(ctx, "account")
	must(e)
	status, e := service.Status(ctx, "status", accepted.Receipt)
	must(e)
	if !processed || status.Status != "completed" || status.CompletionScope != "online" {
		t.Fatal("零对象清单未完成")
	}
	// 本人和案件的引用包含其他学生发起的举报命令及后台处置回执。
	removedRefs := []string{pending, removed, report, ownEntry}
	check(&entity.LearningCourseComment{}, "author_id=?", owner, 0)
	check(&entity.ContentRegistry{}, "id IN ?", removedRefs, 0)
	check(&entity.Report{}, "target_id=?", removed, 0)
	check(&entity.ResourceAudit{}, "target_id IN ?", removedRefs, 0)
	check(&entity.AccessAudit{}, "subject_ref IN ?", removedRefs, 0)
	check(&entity.CommandReceipt{}, "result_ref IN ?", removedRefs, 0)
	check(&entity.CommandReceipt{}, "actor_id=?", owner, 0)
	check(&entity.CollectionSubmission{}, "account_id=?", owner, 0)
	check(&entity.CollectionSubmissionAction{}, "submission_id=?", ownEntry, 0)
	check(&entity.LearningCourse{}, "id=?", course, 1)
	check(&entity.LearningCourseComment{}, "id=? AND status='published'", shared, 1)
	check(&entity.ContentRegistry{}, "id=? AND status='approved'", shared, 1)
	check(&entity.ResourceAudit{}, "target_id=?", shared, 1)
	check(&entity.AccessAudit{}, "subject_ref=?", shared, 1)
	check(&entity.CollectionEvent{}, "id=?", event, 1)
	check(&entity.CollectionSubmission{}, "id=?", peerEntry, 1)
	check(&entity.CollectionSubmissionAction{}, "submission_id=?", peerEntry, 1)
	check(&entity.CommandReceipt{}, "result_ref IN ?", []string{shared, peerEntry}, 3)
}
