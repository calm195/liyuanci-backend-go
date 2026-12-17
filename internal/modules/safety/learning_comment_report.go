package safety

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// visibleOfferingReportTarget 在目录与评论锁内复核当前可举报状态，与撤回及下架互斥。
func visibleOfferingReportTarget(db *gorm.DB, c entity.ContentRegistry, actor string) error {
	if c.AuthorID == actor {
		return command.ErrForbidden
	}
	var verified bool
	if e := db.Raw("SELECT EXISTS (SELECT 1 FROM public.accounts WHERE id=? AND verification='verified')", actor).Scan(&verified).Error; e != nil {
		return e
	}
	if !verified {
		return command.ErrVerificationRequired
	}
	// 与学习目录变更使用同一锁。仅锁当前评论行，治理操作先锁评论再更新案件。
	if e := db.Exec("SELECT pg_advisory_xact_lock_shared(624109181)").Error; e != nil {
		return e
	}
	if c.Kind == entity.LearningCourseCommentKind {
		var course entity.LearningCourseComment
		return found(db.Clauses(clause.Locking{Strength: "SHARE"}).
			Where("id=? AND author_id=? AND status='published'", c.EntityID, c.AuthorID).
			Where("EXISTS (SELECT 1 FROM public.learning_courses lc WHERE lc.id=course_id AND lc.enabled)").Take(&course).Error)
	}
	var row entity.LearningOfferingComment
	return found(db.Clauses(clause.Locking{Strength: "SHARE"}).
		Where("id=? AND author_id=? AND status='published'", c.EntityID, c.AuthorID).
		Where(`EXISTS (
			SELECT 1 FROM public.learning_offerings o
			JOIN public.learning_courses lc ON lc.id=o.course_id AND lc.enabled
			JOIN public.learning_teachers t ON t.id=o.teacher_id AND t.enabled
			JOIN public.learning_colleges k ON k.id=t.college_id AND k.enabled
			WHERE o.id=offering_id AND o.enabled
		)`).Take(&row).Error)
}

func isLearningComment(kind string) bool {
	return kind == entity.LearningCourseCommentKind || kind == entity.LearningOfferingCommentKind
}

func learningReportReceipt(db *gorm.DB, actor, ref, kind string) (Summary, error) {
	var row entity.Report
	if e := db.Where("id=? AND reporter_id=? AND target_kind=?", ref, actor, kind).Take(&row).Error; e != nil {
		return Summary{}, found(e)
	}
	return Summary{ID: row.ID, Version: row.Version, Status: "pending"}, nil
}
