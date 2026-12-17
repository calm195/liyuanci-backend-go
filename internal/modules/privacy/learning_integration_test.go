package privacy

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/migration"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

// TestPostgresLearningApplicationDeletion 用受限清理身份验证重试、私有申请和共享开课的边界。
func TestPostgresLearningApplicationDeletion(t *testing.T) {
	dsn := testconfig.Value("resource_test_dsn")
	if dsn == "" {
		t.Skip("需显式隔离 PostgreSQL")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	open := func(v string) *gorm.DB {
		db, err := gorm.Open(postgres.New(postgres.Config{DSN: v, PreferSimpleProtocol: true}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		must(err)
		pool, err := db.DB()
		must(err)
		t.Cleanup(func() { _ = pool.Close() })
		return db
	}
	parent := open(dsn)
	var base string
	must(parent.Raw("SELECT current_database()").Scan(&base).Error)
	if base != "postgres" && base != "liyuanci" && base != "whisper_test" {
		t.Fatal("拒绝非测试父库")
	}
	name := "learning_cleanup_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	child := strings.Replace(dsn, "dbname="+base+" ", "dbname="+name+" ", 1)
	if child == dsn {
		t.Fatal("缺少显式测试库名")
	}
	must(parent.Exec("CREATE DATABASE " + name).Error)
	t.Cleanup(func() { must(parent.Exec("DROP DATABASE " + name).Error) })
	db := open(child)
	ctx, log := context.Background(), zap.NewNop()
	must(migration.Run(ctx, db, log, "up"))
	must(testconfig.ApplyDatabaseRoles(ctx, db, log))
	cleaner := open(child + " options='-c role=liyuanci_privacy_maintenance'")
	applicant, peer, staff := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{applicant, peer} {
		must(db.Create(&entity.Account{ID: id, Nickname: "学习测试", Verification: "verified"}).Error)
	}
	ref := uuid.NewString()
	must(db.Create(&entity.AdminAccount{ID: staff, CredentialRef: &ref}).Error)
	col, teacher, course, off := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	must(db.Exec("INSERT INTO public.learning_colleges VALUES(?, '学院',true,1)", col).Error)
	must(db.Exec("INSERT INTO public.learning_teachers VALUES(?, '教师',?,true,1)", teacher, col).Error)
	must(db.Exec("INSERT INTO public.learning_courses VALUES(?, '课程','general_elective',true,1)", course).Error)
	must(db.Exec("INSERT INTO public.learning_offerings(id,teacher_id,course_id,enabled,version) VALUES(?,?,?,true,1)", off, teacher, course).Error)
	ids, comments := map[string]string{}, map[string]string{}
	style := "balanced"
	now := time.Now().UTC()
	key := sha256.Sum256([]byte("synthetic"))
	for _, id := range []string{applicant, peer} {
		facts, err := json.Marshal(map[string]any{"teacher_id": teacher, "course_id": course, "teacher_name": "教师", "course_name": "课程", "course_type": "general_elective", "college_name": "学院"})
		must(err)
		r := entity.LearningApplication{ID: uuid.NewString(), ApplicantID: id, Kind: "offering", Status: "pending", Version: 1, Facts: facts, CourseID: &course, TeacherID: &teacher, SourceCipher: json.RawMessage(`{"test":"encrypted"}`), TextReviewState: "none", VoteChoice: &style, VoteState: "deferred", VoteSeq: 1, SubmittedAt: now, SubmitKey: key[:], SubmitHash: key[:]}
		must(db.Create(&r).Error)
		ids[id] = r.ID
		comment := entity.LearningOfferingComment{ID: uuid.NewString(), OfferingID: off, AuthorID: id,
			Status: "pending", Version: 1, CreatedAt: now, BodyCipher: json.RawMessage(`{"test":"comment"}`)}
		must(db.Create(&comment).Error)
		comments[id] = comment.ID
		short := entity.LearningCourseComment{ID: uuid.NewString(), CourseID: course, AuthorID: id, Status: "pending", Version: 1, CreatedAt: now, BodyCipher: comment.BodyCipher}
		must(db.Create(&short).Error)
		must(db.Create(&entity.ContentRegistry{ID: short.ID, Kind: entity.LearningCourseCommentKind, EntityID: short.ID, AuthorID: id, ContentVersion: 1, Status: "human_required", SchoolDetectionVersion: "test", SchoolDetectionState: "pending"}).Error)
		must(db.Create(&entity.ResourceAudit{ID: uuid.NewString(), ActorID: staff, TargetID: short.ID, Operation: "learning.comment.rejected", Version: 2, CreatedAt: now}).Error)
		must(db.Create(&entity.ContentRegistry{ID: comment.ID, Kind: entity.LearningOfferingCommentKind,
			EntityID: comment.ID, AuthorID: id, ContentVersion: 1, Status: "human_required",
			SchoolDetectionVersion: "test", SchoolDetectionState: "pending"}).Error)
		must(db.Create(&entity.ResourceAudit{ID: uuid.NewString(), ActorID: staff, TargetID: comment.ID,
			Operation: "learning.comment.rejected", Version: 2, CreatedAt: now}).Error)
		must(db.Create(&entity.LearningStyleIntent{AccountID: id, TeacherID: teacher, CourseID: course, Seq: 2}).Error)
		must(db.Create(&entity.LearningStyleVote{AccountID: id, OfferingID: off, Style: &style, Version: 1}).Error)
		must(db.Create(&entity.ResourceAudit{ID: uuid.NewString(), ActorID: staff, TargetID: r.ID, Operation: "learning.application.fill", Version: 2, CreatedAt: now}).Error)
	}
	// 已有课程的学分申请也随本人清理，共享课程及其他申请人的资料须保留。
	creditFacts, err := json.Marshal(map[string]any{
		"course_id": course, "course_name": "课程", "course_type": "general_elective", "course_version": 1,
		"base": map[string]any{"credits": nil, "credit_category": nil}, "changes": map[string]any{"credits": 3},
	})
	must(err)
	creditKey := sha256.Sum256([]byte("credit"))
	credit := entity.LearningApplication{ID: uuid.NewString(), ApplicantID: applicant, Kind: "course_credit", Status: "pending", Version: 1,
		Facts: creditFacts, CourseID: &course, TextReviewState: "none", VoteState: "none", SubmittedAt: now, SubmitKey: creditKey[:], SubmitHash: creditKey[:]}
	must(db.Create(&credit).Error)
	must(db.Exec("UPDATE public.accounts SET lifecycle='deleting' WHERE id=?", applicant).Error)
	count := func(table, condition string, args ...any) int64 {
		t.Helper()
		var n int64
		must(db.Table(table).Where(condition, args...).Count(&n).Error)
		return n
	}
	stop := errors.New("模拟事务结束前失败")
	e := cleaner.Transaction(func(tx *gorm.DB) error {
		if err := cleanAccount(tx, applicant); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(e, stop) || count("public.learning_applications", "applicant_id=?", applicant) != 2 {
		t.Fatalf("回滚后记录不完整：%v", e)
	}
	for range 2 {
		must(cleaner.Transaction(func(tx *gorm.DB) error { return cleanAccount(tx, applicant) }))
	}
	for _, tab := range []struct{ table, col string }{{"learning_applications", "applicant_id"}, {"learning_offering_comments", "author_id"}, {"learning_course_comments", "author_id"}, {"learning_style_votes", "account_id"}, {"learning_style_intents", "account_id"}} {
		if count("public."+tab.table, tab.col+"=?", applicant) != 0 || count("public."+tab.table, tab.col+"=?", peer) != 1 {
			t.Fatal("清理未按账号隔离", tab)
		}
	}
	if count("public.content_registry", "id=?", comments[applicant]) != 0 ||
		count("public.content_registry", "id=?", comments[peer]) != 1 ||
		count("public.resource_audits", "target_id=?", comments[applicant]) != 0 ||
		count("public.resource_audits", "target_id=?", comments[peer]) != 1 {
		t.Fatal("评论清理遗留正文登记或审计，或误伤其他学生")
	}
	if count("public.learning_courses", "id=?", course) != 1 || count("public.learning_offerings", "id=?", off) != 1 || count("public.resource_audits", "target_id=?", ids[peer]) != 1 || count("public.resource_audits", "target_id=?", ids[applicant]) != 0 {
		t.Fatal("清理误伤共享目录或遗留审核记录")
	}
}
