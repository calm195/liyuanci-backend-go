package resourceplaza

import (
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
)

// nextStyleIntent 在已加锁的账号和目录下推进本人操作次序，空取消也是一次明确选择。
func nextStyleIntent(db *gorm.DB, account, teacher, course string) (int64, error) {
	var seq int64
	err := db.Raw(`INSERT INTO public.learning_style_intents(account_id,teacher_id,course_id,seq) VALUES(?,?,?,1)
 ON CONFLICT(account_id,teacher_id,course_id) DO UPDATE SET seq=learning_style_intents.seq+1 RETURNING seq`, account, teacher, course).Scan(&seq).Error
	return seq, err
}

func advanceOfferingIntent(db *gorm.DB, account, id string) error {
	var o entity.LearningOffering
	if err := db.Select("teacher_id,course_id").Where("id=?", id).Take(&o).Error; err != nil {
		return err
	}
	_, err := nextStyleIntent(db, account, o.TeacherID, o.CourseID)
	return err
}

// applyDeferredStyle 由审批事务持有投稿账号与目录写锁。即使更新的选择为取消，也要保留。
func (s *Service) applyDeferredStyle(db *gorm.DB, r *entity.LearningApplication, id string) error {
	if r.VoteState != "deferred" {
		return nil
	}
	if err := db.Exec("SELECT set_config('app.learning_applicant',?,true)", r.ApplicantID).Error; err != nil {
		return err
	}
	var intent entity.LearningStyleIntent
	if err := db.Where("account_id=? AND teacher_id=? AND course_id=?", r.ApplicantID, *r.TeacherID, *r.CourseID).Take(&intent).Error; err != nil {
		return err
	}
	if intent.Seq != r.VoteSeq {
		r.VoteState = "superseded"
		return nil
	}
	var version int64
	if err := db.Model(&entity.LearningStyleVote{}).Select("version").Where("account_id=? AND offering_id=?", r.ApplicantID, id).Scan(&version).Error; err != nil {
		return err
	}
	if err := s.saveStyle(db, actor{ID: r.ApplicantID}, id, LearningInput{ExpectedVoteVersion: version, Style: r.VoteChoice}); err != nil {
		return err
	}
	r.VoteState = "applied"
	return nil
}
