package resourceplaza

import (
	"gorm.io/gorm"
	"strings"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// CourseComments 返回只读的服务配置副本，两种评价共用治理流程，表、密文和幂等范围隔离。
func (s *Service) CourseComments() *Service {
	copy := *s
	copy.courseComments = true
	return &copy
}

// 表名、列名和密文用途仅从路由绑定选择，不接收客户端传入的表达式。
func (s *Service) commentKind() string {
	if s.courseComments {
		return entity.LearningCourseCommentKind
	}
	return entity.LearningOfferingCommentKind
}
func (s *Service) commentTable() string {
	if s.courseComments {
		return entity.LearningCourseComment{}.TableName()
	}
	return entity.LearningOfferingComment{}.TableName()
}
func (s *Service) subjectColumn() string {
	if s.courseComments {
		return "course_id"
	}
	return "offering_id"
}
func (s *Service) bodyPurpose() string {
	if s.courseComments {
		return "learning_course_comment_body"
	}
	return commentBodyPurpose
}
func (s *Service) commentScope(action string) string {
	if s.courseComments {
		return "learning.course.comment." + action
	}
	return "learning.comment." + action
}
func (s *Service) visibleSubject(db *gorm.DB, id string) (bool, error) {
	if !s.courseComments {
		return s.visibleOffering(db, id)
	}
	ok, err := hasRows(db, "SELECT 1 FROM public.learning_courses WHERE id=? AND enabled", id)
	if !ok && err == nil {
		err = command.ErrNotFound
	}
	return ok, err
}

// commentRecord 读取两个独立表的共同字段，目标外键只有一项存在。
type commentRecord struct {
	entity.LearningOfferingComment
	CourseID string
}

func (row commentRecord) subjectID() string {
	if row.CourseID != "" {
		return row.CourseID
	}
	return row.OfferingID
}
func (s *Service) commentRows(db *gorm.DB) *gorm.DB {
	return db.Table(s.commentTable())
}
func (s *Service) insertComment(db *gorm.DB, row *commentRecord) error {
	if !s.courseComments {
		return db.Create(&row.LearningOfferingComment).Error
	}
	return db.Create(&entity.LearningCourseComment{
		ID: row.ID, CourseID: row.CourseID, AuthorID: row.AuthorID,
		PreviousCommentID: row.PreviousCommentID, BodyCipher: row.BodyCipher, Status: row.Status, Version: row.Version,
		CreatedAt: row.CreatedAt, PublishedAt: row.PublishedAt,
	}).Error
}

// combinedCases 先合并可见记录标识，再统一排序和截页，仅读取本页的密文。
func (s *Service) combinedCases(db *gorm.DB, q Query, reports bool) (any, error) {
	parts := make([]*gorm.DB, 2)
	if q.Scope == "" {
		q.Scope = "offering"
		if s.courseComments {
			q.Scope = "course"
		}
	}
	for i, scope := range []string{"course", "offering"} {
		part := *s
		part.courseComments = i == 0
		query := part.commentRows(db).Where("EXISTS (SELECT 1 FROM public.accounts a WHERE a.id=author_id AND a.lifecycle='active')")
		if reports {
			query = part.commentReportBase(db)
		}
		if q.Status != "all" {
			if reports {
				query = query.Where("status IN ('pending','processing')")
			} else {
				query = query.Where("status='pending'")
			}
		}
		target := "id"
		if reports {
			target = "target_id"
		}
		parts[i] = query.Select("id,created_at,"+target+" AS comment_id,?::text AS source", scope)
	}
	union := db.Table("(? UNION ALL ?) AS candidates", parts[0], parts[1])
	if q.Scope != "all" {
		union = union.Where("source=?", q.Scope)
	}
	if q.Q != "" {
		ids, e := s.searchCases(db, union, q.Q)
		if e != nil {
			return nil, e
		}
		union = union.Where("id IN ?", ids)
	}
	var rows []struct{ ID, Source string }
	out := commentPage[any]{Items: []any{}, PageSize: q.Limit}
	if e := union.Session(&gorm.Session{}).Count(&out.Total).Error; e != nil {
		return out, e
	}
	out.Page = min(q.Page, max(1, int((out.Total+int64(q.Limit)-1)/int64(q.Limit))))
	if e := union.Order("created_at DESC,source DESC,id DESC").Offset((out.Page - 1) * q.Limit).Limit(q.Limit).Scan(&rows).Error; e != nil {
		return out, e
	}
	for _, row := range rows {
		part := *s
		part.courseComments = row.Source == "course"
		if reports {
			r, e := part.findCommentReport(db, row.ID, false)
			if e != nil {
				return out, e
			}
			item, e := part.projectCommentReport(db, r, false)
			if e != nil {
				return out, e
			}
			out.Items = append(out.Items, item)
		} else {
			r, e := part.findComment(db, row.ID, false)
			if e != nil {
				return out, e
			}
			item, e := part.projectCommentCase(db, r, false)
			if e != nil {
				return out, e
			}
			out.Items = append(out.Items, item)
		}
	}
	return out, nil
}

// searchCases 在已授权的同一快照内按来源批量取密文。搜索结果只留标识，分页前不截断正文。
// 超出上限返回输入错误，避免在密文库内无限扫描或只搜索当前页造成漏报。
func (s *Service) searchCases(db, union *gorm.DB, word string) ([]string, error) {
	const maxSearch = 2000
	var keys []struct{ ID, CommentID, Source string }
	if e := union.Session(&gorm.Session{}).Limit(maxSearch + 1).Scan(&keys).Error; e != nil {
		return nil, e
	}
	if len(keys) > maxSearch {
		return nil, command.ErrInvalid
	}
	word = strings.ToLower(word)
	var result []string
	for _, source := range []string{"course", "offering"} {
		refs := map[string][]string{}
		var ids []string
		for _, key := range keys {
			if key.Source != source {
				continue
			}
			if len(refs[key.CommentID]) == 0 {
				ids = append(ids, key.CommentID)
			}
			refs[key.CommentID] = append(refs[key.CommentID], key.ID)
		}
		if len(ids) == 0 {
			continue
		}
		part := *s
		part.courseComments = source == "course"
		var rows []struct {
			entity.LearningOfferingComment
			CourseName, TeacherName string
		}
		sql := "SELECT h.id,h.body_cipher,c.name AS course_name,t.name AS teacher_name" + offeringJoins + " JOIN public.learning_offering_comments h ON h.offering_id=o.id WHERE h.id IN ?"
		if part.courseComments {
			sql = "SELECT h.id,h.body_cipher,c.name AS course_name FROM public.learning_course_comments h JOIN public.learning_courses c ON c.id=h.course_id WHERE h.id IN ?"
		}
		if e := db.Raw(sql, ids).Scan(&rows).Error; e != nil {
			return nil, e
		}
		for _, row := range rows {
			if !strings.Contains(strings.ToLower(row.CourseName), word) && !strings.Contains(strings.ToLower(row.TeacherName), word) {
				body, e := part.commentBody(db, commentRecord{LearningOfferingComment: row.LearningOfferingComment})
				if e != nil {
					return nil, e
				}
				if !strings.Contains(strings.ToLower(body), word) {
					continue
				}
			}
			result = append(result, refs[row.ID]...)
		}
	}
	return result, nil
}
