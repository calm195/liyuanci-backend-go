package resourceplaza

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

var learningTables = map[string]string{
	"colleges": "public.learning_colleges", "teachers": "public.learning_teachers",
	"courses": "public.learning_courses", "offerings": "public.learning_offerings", "entries": "public.learning_entries",
}

func learningConflict(err error) error {
	var state interface{ SQLState() string }
	if errors.As(err, &state) && slices.Contains([]string{"23505", "23503"}, state.SQLState()) {
		return command.ErrConflict
	}
	return err
}

// WriteLearning 在主体锁内获取目录写锁或开课评价锁，保证引用与版本检查和写入原子化。
func (s *Service) WriteLearning(ctx context.Context, token, rid, key, kind, action, id string, in LearningInput) (out any, err error) {
	defer s.done("learning."+kind+"."+action, rid, time.Now(), &err)
	if learningTables[kind] == "" || len(key) == 0 || len(key) > 128 {
		return nil, command.ErrInvalid
	}
	if !slices.Contains([]string{"create", "update", "publish", "withdraw", "vote"}, action) ||
		(action == "vote" && kind != "offerings") ||
		((action == "publish" || action == "withdraw") && kind != "entries") ||
		(action == "create" && (kind == "entries" || id != "")) {
		return nil, command.ErrInvalid
	}
	if action != "create" {
		if _, err = ID(id); err != nil {
			return nil, err
		}
	}
	if err = in.validate(kind, action); err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(in)
	// 旧请求继续使用原字节摘要。新版全量课程表单即使两项均为空，也有清除语义。
	if LearningCreditsEnabled(ctx) && kind == "courses" {
		raw = append([]byte("course-credits/"), raw...)
	}
	hash := sha256.Sum256(raw)
	keyHash := sha256.Sum256([]byte(key))
	scope := "learning." + kind + "." + action + "." + id
	err = s.transaction(ctx, token, action != "vote", true, func(db *gorm.DB, a actor) error {
		// 目录操作很少，单写锁让跨学院、教师、课程及映射的启停校验在同一锁序中完成。
		lock := "SELECT pg_advisory_xact_lock(624109181)"
		if action == "vote" {
			lock = "SELECT pg_advisory_xact_lock_shared(624109181)"
		}
		if e := db.Exec(lock).Error; e != nil {
			return e
		}
		actorKind := "admin"
		if action == "vote" {
			actorKind = "student"
			// 不同学生在同一开课交票时，回执的汇总计数对应一份确定的提交顺序。
			if e := db.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,38))", id).Error; e != nil {
				return e
			}
			if _, e := s.visibleOffering(db, id); e != nil {
				return e
			}
		}
		var prior []entity.CommandReceipt
		if e := db.Where("actor_kind=? AND actor_id=? AND command_kind=? AND key_hash=?", actorKind, a.ID, scope, keyHash[:]).Find(&prior).Error; e != nil {
			return e
		}
		ref := id
		if len(prior) > 0 {
			if !bytes.Equal(hash[:], prior[0].RequestHash) {
				return command.ErrIdempotencyConflict
			}
			ref = prior[0].ResultRef
		} else {
			var e error
			if action == "vote" {
				e = s.saveStyle(db, a, id, in)
				if e == nil {
					e = advanceOfferingIntent(db, a.ID, id)
				}
			} else {
				ref, e = s.saveLearning(db, a, kind, action, id, in)
			}
			if e != nil {
				return learningConflict(e)
			}
			receipt := entity.CommandReceipt{ActorKind: actorKind, ActorID: a.ID, CommandKind: scope, KeyHash: keyHash[:], RequestHash: hash[:], ResultRef: ref, LifecycleBound: true, ExpiresAt: a.Now.Add(24 * time.Hour)}
			if e = db.Create(&receipt).Error; e != nil {
				return e
			}
		}
		if action == "vote" {
			out, err = s.styleResult(db, a, ref)
		} else {
			out, err = s.directoryDetail(db, a, kind, ref)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func hasRows(db *gorm.DB, sql string, args ...any) (bool, error) {
	var result bool
	err := db.Raw("SELECT EXISTS ("+sql+")", args...).Scan(&result).Error
	return result, err
}

func requireLearningReference(db *gorm.DB, table, id string, active bool) error {
	query := "SELECT 1 FROM " + table + " WHERE id=?"
	if active {
		query += " AND enabled"
	}
	found, err := hasRows(db, query, id)
	if err != nil {
		return err
	}
	if !found {
		return command.ErrConflict
	}
	return nil
}

// DirectoryReference 是阻止当前目录停用、可由运营定位的记录。
type DirectoryReference struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

// DirectoryDisableConflict 给出活动引用总数和有界样例，仍按状态冲突处理。
type DirectoryDisableConflict struct {
	Total int64                `json:"total"`
	Items []DirectoryReference `json:"items"`
}

// Error 保持领域状态冲突的错误分类。
func (*DirectoryDisableConflict) Error() string { return command.ErrConflict.Error() }

// Unwrap 允许调用者按通用状态冲突识别。
func (*DirectoryDisableConflict) Unwrap() error { return command.ErrConflict }

// checkDirectoryDisable 只阻止仍在使用的活动引用。资料草稿或离线资料保留关联供编辑。
func checkDirectoryDisable(db *gorm.DB, kind, id string) error {
	const offeringReferences = `SELECT 'offerings' AS kind, o.id, c.name || ' · ' || t.name AS name
		FROM public.learning_offerings o JOIN public.learning_courses c ON c.id=o.course_id
		JOIN public.learning_teachers t ON t.id=o.teacher_id WHERE o.enabled AND `
	const resourceReferences = `SELECT 'resources' AS kind, id,
		CASE WHEN privacy_blocked THEN '资料已受限' ELSE title END AS name
		FROM public.resource_materials WHERE status='published' AND `
	var query string
	args := []any{id}
	switch kind {
	case "colleges":
		query = `SELECT 'teachers' AS kind, id, name FROM public.learning_teachers WHERE college_id=? AND enabled`
	case "teachers":
		query = offeringReferences + "o.teacher_id=?"
	case "courses":
		query = offeringReferences + "o.course_id=? UNION ALL " + resourceReferences + "course_id=?"
		args = append(args, id)
	case "offerings":
		query = resourceReferences + "offering_id=?"
	default:
		return nil
	}
	var rows []struct {
		DirectoryReference `gorm:"embedded"`
		Total              int64
	}
	if err := db.Raw(`SELECT kind,id,name,count(*) OVER () AS total FROM (`+query+`) AS refs ORDER BY kind,id LIMIT 20`, args...).Scan(&rows).Error; err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	conflict := &DirectoryDisableConflict{Total: rows[0].Total, Items: make([]DirectoryReference, 0, len(rows))}
	for _, row := range rows {
		conflict.Items = append(conflict.Items, row.DirectoryReference)
	}
	return conflict
}

// currentLearningVersion 与目录写锁配合；返回稳定 not-found/乐观版本错误。
func currentLearningVersion(db *gorm.DB, kind, id string, expected int64) (bool, error) {
	var current struct {
		Version int64
		Enabled bool
	}
	result := db.Table(learningTables[kind]).Select("version,enabled").Where("id=?", id).Scan(&current)
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected == 0 {
		return false, command.ErrNotFound
	}
	if current.Version != expected {
		return false, command.ErrVersionConflict
	}
	if current.Version >= MaxInteger {
		return false, command.ErrUnavailable
	}
	return current.Enabled, nil
}

func (s *Service) saveLearning(db *gorm.DB, a actor, kind, action, id string, in LearningInput) (string, error) {
	version := int64(1)
	table := learningTables[kind]
	var courseAvailabilityChanged bool
	if action == "create" {
		id = uuid.NewString()
	} else {
		enabled, err := currentLearningVersion(db, kind, id, in.ExpectedVersion)
		if err != nil {
			return "", err
		}
		courseAvailabilityChanged = kind == "courses" && enabled != in.Enabled
		version = in.ExpectedVersion + 1
	}
	if action == "update" && !in.Enabled {
		if err := checkDirectoryDisable(db, kind, id); err != nil {
			return "", err
		}
	}
	values := map[string]any{"version": version}
	if action == "publish" || action == "withdraw" {
		if err := guidePublication(db, id, action, values); err != nil {
			return "", err
		}
	} else {
		values["enabled"] = in.Enabled
		if kind != "offerings" {
			values["name"] = in.Name
		}
		switch kind {
		case "courses":
			values["type"] = in.Type
			if LearningCreditsEnabled(db.Statement.Context) {
				values["credits"], values["credit_category"] = in.Credits, in.CreditCategory
			} else if action == "update" && in.Type != "general_elective" {
				conflict, e := hasRows(db, "SELECT 1 FROM public.learning_courses WHERE id=? AND credit_category IS NOT NULL", id)
				if e != nil {
					return "", e
				}
				if conflict {
					return "", blocked("learning_upgrade_required")
				}
			}
		case "teachers":
			if err := requireLearningReference(db, learningTables["colleges"], in.CollegeID, in.Enabled); err != nil {
				return "", err
			}
			values["college_id"] = in.CollegeID
		case "offerings":
			if err := offeringValues(db, id, action, in, values); err != nil {
				return "", err
			}
		case "entries":
			if err := entryValues(db, id, in, values); err != nil {
				return "", err
			}
		}
	}
	var e error
	if action == "create" {
		values["id"] = id
		e = db.Table(table).Create(values).Error
	} else {
		e = db.Table(table).Where("id=?", id).Updates(values).Error
	}
	if e != nil {
		return "", e
	}
	// 停用和重新启用都使此前打开的待复核决定过期，改名不影响审核版本。
	if courseAvailabilityChanged {
		if e = db.Model(&entity.LearningCourseComment{}).Where("course_id=? AND status='pending'", id).UpdateColumn("version", gorm.Expr("version+1")).Error; e != nil {
			return "", e
		}
	}
	if e = s.audit(db, a, "learning."+kind+"."+action, id, version, ""); e != nil {
		return "", e
	}
	return id, nil
}

func offeringValues(db *gorm.DB, id, action string, in LearningInput, values map[string]any) error {
	if err := requireLearningReference(db, learningTables["courses"], in.CourseID, in.Enabled); err != nil {
		return err
	}
	if err := requireLearningReference(db, learningTables["teachers"], in.TeacherID, in.Enabled); err != nil {
		return err
	}
	if action == "update" {
		// 开课 ID 承载专属资料与学生评价，不能通过换教师或换课让旧资料归到另一人名下。
		found, e := hasRows(db, "SELECT 1 FROM public.learning_offerings WHERE id=? AND course_id=? AND teacher_id=?", id, in.CourseID, in.TeacherID)
		if e != nil {
			return e
		}
		if !found {
			return command.ErrConflict
		}
	}
	values["course_id"], values["teacher_id"] = in.CourseID, in.TeacherID
	if in.Style != nil {
		return blocked("learning_upgrade_required")
	}
	values["classroom_weeks"], values["lab_weeks"] = in.ClassroomWeeks, in.LabWeeks
	values["regular"], values["exam"], values["paper"], values["lab"] = nil, nil, nil, nil
	if g := in.Grading; g != nil {
		values["regular"], values["exam"], values["paper"], values["lab"] = g.Regular, g.Exam, g.Paper, g.Lab
	}
	return nil
}

func entryValues(db *gorm.DB, id string, in LearningInput, values map[string]any) error {
	values["sort_order"] = in.SortOrder
	values["draft_guide"] = nil
	if in.DraftGuide != nil {
		isGuide, e := hasRows(db, "SELECT 1 FROM public.learning_entries WHERE id=? AND entry_type='guide'", id)
		if e != nil {
			return e
		}
		if !isGuide {
			return command.ErrInvalid
		}
		raw, _ := json.Marshal(in.DraftGuide)
		values["draft_guide"] = gorm.Expr("?::jsonb", string(raw))
	}
	if len(in.CategoryIDs) > 0 {
		var count int64
		if e := db.Model(&entity.ResourceCategory{}).Where("enabled AND id IN ?", in.CategoryIDs).Count(&count).Error; e != nil {
			return e
		}
		if int(count) != len(in.CategoryIDs) {
			return command.ErrConflict
		}
	}
	if e := db.Where("entry_id=?", id).Delete(&entity.LearningEntryCategory{}).Error; e != nil {
		return e
	}
	members := make([]entity.LearningEntryCategory, 0, len(in.CategoryIDs))
	for _, cid := range in.CategoryIDs {
		members = append(members, entity.LearningEntryCategory{EntryID: id, CategoryID: cid})
	}
	if len(members) > 0 {
		return db.Create(&members).Error
	}
	return nil
}

func guidePublication(db *gorm.DB, id, action string, values map[string]any) error {
	var entry entity.LearningEntry
	if e := db.Where("id=?", id).Take(&entry).Error; e != nil {
		return e
	}
	if entry.EntryType != "guide" {
		return command.ErrInvalid
	}
	if action == "withdraw" {
		if len(entry.Guide) == 0 {
			return command.ErrConflict
		}
		values["guide"] = nil
		return nil
	}
	var guide LearningGuide
	if !entry.Enabled || json.Unmarshal(entry.DraftGuide, &guide) != nil {
		return command.ErrConflict
	}
	for _, v := range []string{guide.AcademicYear, guide.Audience, guide.Source, guide.Body, guide.UpdatedDate} {
		if strings.TrimSpace(v) == "" {
			return command.ErrConflict
		}
	}
	values["guide"] = gorm.Expr("draft_guide")
	return nil
}

func (s *Service) visibleOffering(db *gorm.DB, id string) (bool, error) {
	found, e := hasRows(db, "SELECT 1"+offeringJoins+" WHERE o.id=? AND "+activeOffering, id)
	if e == nil && !found {
		e = command.ErrNotFound
	}
	return found, e
}

func (s *Service) saveStyle(db *gorm.DB, a actor, id string, in LearningInput) error {
	var votes []entity.LearningStyleVote
	if e := db.Where("offering_id=? AND account_id=?", id, a.ID).Find(&votes).Error; e != nil {
		return e
	}
	if len(votes) == 0 {
		if in.ExpectedVoteVersion != 0 {
			return command.ErrVersionConflict
		}
		if in.Style == nil {
			return nil
		}
		return db.Create(&entity.LearningStyleVote{OfferingID: id, AccountID: a.ID, Style: in.Style, Version: 1}).Error
	}
	old := votes[0]
	if in.ExpectedVoteVersion != old.Version {
		return command.ErrVersionConflict
	}
	if old.Style == nil && in.Style == nil || old.Style != nil && in.Style != nil && *old.Style == *in.Style {
		return nil
	}
	if old.Version == MaxInteger {
		return command.ErrUnavailable
	}
	return db.Model(&old).Updates(map[string]any{"style": in.Style, "version": old.Version + 1}).Error
}

func (s *Service) styleResult(db *gorm.DB, a actor, id string) (map[string]any, error) {
	row, e := s.directoryDetail(db, a, "offerings", id)
	if e != nil {
		return nil, e
	}
	return map[string]any{"offering_id": id, "my_style": row["my_style"], "my_style_version": row["my_style_version"], "style_summary": row["style_summary"], "can_vote": row["can_vote"]}, nil
}
