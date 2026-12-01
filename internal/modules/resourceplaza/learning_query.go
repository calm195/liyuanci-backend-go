package resourceplaza

import (
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

const offeringJoins = ` FROM public.learning_offerings o
JOIN public.learning_courses c ON c.id=o.course_id
JOIN public.learning_teachers t ON t.id=o.teacher_id
JOIN public.learning_colleges k ON k.id=t.college_id`
const activeOffering = "o.enabled AND c.enabled AND t.enabled AND k.enabled"

// learningSource 只投影相应主体需要的字段；学生目录的关联名称仅从启用对象中取得。
func learningSource(db *gorm.DB, a actor, kind string) (*gorm.DB, error) {
	var sql string
	var args []any
	switch kind {
	case "colleges":
		sql = "SELECT id,name,enabled,version FROM public.learning_colleges"
	case "courses":
		fields := "id,name,type,enabled,version"
		if LearningCreditsEnabled(db.Statement.Context) {
			fields += ",credits,credit_category"
		}
		sql = "SELECT " + fields + " FROM public.learning_courses"
	case "teachers":
		sql = `SELECT t.id,t.name,t.enabled,t.version,t.college_id,k.name AS college_name
            FROM public.learning_teachers t JOIN public.learning_colleges k ON k.id=t.college_id`
		if !a.Admin {
			sql += " WHERE k.enabled"
		}
	case "offerings":
		sql = `SELECT o.id,o.course_id,c.name AS course_name,o.teacher_id,t.name AS teacher_name,
            t.college_id,k.name AS college_name,o.enabled,o.version,o.classroom_weeks,o.lab_weeks,
            CASE WHEN o.regular IS NOT NULL THEN jsonb_build_object('regular',o.regular,'exam',o.exam,'paper',o.paper,'lab',o.lab) END AS grading`
		if !LearningCreditsEnabled(db.Statement.Context) {
			sql += ",NULL::text AS style"
		}
		if !a.Admin {
			sql += `,public.learning_style_summary(o.id) AS style_summary,mine.style AS my_style,
                COALESCE(mine.version,0) AS my_style_version,?::boolean AS can_vote`
			args = append(args, !a.Muted)
		}
		sql += offeringJoins
		if !a.Admin {
			sql += " LEFT JOIN public.learning_style_votes mine ON mine.offering_id=o.id AND mine.account_id=? WHERE " + activeOffering
			args = append(args, a.ID)
		}
	case "entries":
		sql = `SELECT e.id,e.name,e.enabled,e.version,e.code,e.group_code AS "group",e.entry_type,e.sort_order,e.guide,
            COALESCE((SELECT jsonb_agg(b.category_id ORDER BY b.category_id)
                FROM public.learning_entry_categories b JOIN public.resource_categories c ON c.id=b.category_id
                WHERE b.entry_id=e.id AND c.enabled),'[]'::jsonb) AS category_ids`
		if a.Admin {
			sql += ", e.draft_guide"
		}
		sql += " FROM public.learning_entries e"
	default:
		return nil, command.ErrInvalid
	}
	query := db.Table("(?) AS d", db.Raw(sql, args...))
	if !a.Admin {
		query = query.Where("d.enabled")
	}
	return query, nil
}

func filterDirectory(db *gorm.DB, a actor, kind string, q LearningQuery) *gorm.DB {
	if q.Name != "" {
		db = db.Where(exactLearningName("d.name"), Fold(q.Name))
	}
	if q.Enabled != "" {
		db = db.Where("d.enabled=?", q.Enabled == "true")
	}
	if q.Type != "" {
		db = db.Where("d.type=?", q.Type)
	}
	if q.Credits != 0 {
		db = db.Where("d.credits=?", q.Credits)
	}
	if q.CreditCategory != "" {
		db = db.Where("d.credit_category=?", q.CreditCategory)
	}
	if q.CollegeID != "" {
		db = db.Where("d.college_id=?", q.CollegeID)
	}
	if q.CourseID != "" {
		db = db.Where("d.course_id=?", q.CourseID)
	}
	if q.TeacherID != "" {
		if kind == "courses" {
			db = db.Where("EXISTS (SELECT 1 FROM public.learning_offerings o WHERE o.course_id=d.id AND o.teacher_id=?)", q.TeacherID)
		} else {
			db = db.Where("d.teacher_id=?", q.TeacherID)
		}
	}
	if q.Q == "" {
		return db
	}
	needle := Fold(q.Q)
	switch kind {
	case "courses":
		sub := "SELECT 1" + offeringJoins + " WHERE o.course_id=d.id AND strpos(lower(t.name),?)>0"
		if !a.Admin {
			sub += " AND " + activeOffering
		}
		return db.Where("strpos(lower(d.name),?)>0 OR EXISTS ("+sub+")", needle, needle)
	case "teachers":
		return db.Where("strpos(lower(d.name),?)>0 OR strpos(lower(d.college_name),?)>0", needle, needle)
	case "offerings":
		return db.Where("strpos(lower(d.teacher_name),?)>0 OR strpos(lower(d.course_name),?)>0", needle, needle)
	default:
		return db.Where("strpos(lower(d.name),?)>0", needle)
	}
}

// directoryRows 由 SQL 明确序列化 UUID、日期及嵌套 JSON，避免驱动推断 jsonb 为字节串。
func directoryRows(db *gorm.DB) ([]map[string]any, error) {
	var encoded []string
	if err := db.Select("row_to_json(d)::text").Scan(&encoded).Error; err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(encoded))
	for _, row := range encoded {
		var item map[string]any
		if err := json.Unmarshal([]byte(row), &item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func (s *Service) directoryPage(db *gorm.DB, a actor, kind string, q LearningQuery) (any, error) {
	base, err := learningSource(db, a, kind)
	if err != nil {
		return nil, err
	}
	query := filterDirectory(base, a, kind, q)
	bind := q
	bind.Cursor = ""
	wire, _ := json.Marshal(bind)
	op := "learning/" + kind + "/" + string(wire)
	if LearningCreditsEnabled(db.Statement.Context) {
		op += "/credits"
	}
	cursorQuery := Query{Cursor: q.Cursor, Limit: q.Limit}
	after, err := s.after(a, op, cursorQuery)
	if err != nil {
		return nil, err
	}
	if kind == "entries" {
		if after.ID != "" {
			query = query.Where("(d.sort_order,d.id)>(?,?::uuid)", after.Sort, after.ID)
		}
		query = query.Order("d.sort_order ASC")
	} else if after.ID != "" {
		query = query.Where("d.id>?", after.ID)
	}
	page, paging, err := command.NumberedPage(query, q.Page, q.Limit)
	if err != nil {
		return nil, err
	}
	rows, err := directoryRows(page.Order("d.id ASC"))
	if err != nil {
		return nil, err
	}
	var next *string
	if len(rows) > q.Limit {
		rows = rows[:q.Limit]
		last := rows[len(rows)-1]
		c := cursor{ID: last["id"].(string)}
		if kind == "entries" {
			c.Sort = int(last["sort_order"].(float64))
		}
		if next, err = s.next(a, op, cursorQuery, c); err != nil {
			return nil, err
		}
	}
	items := make([]any, len(rows))
	for i, row := range rows {
		items[i] = row
	}
	return resourcePage(items, next, paging), nil
}

func (s *Service) directoryDetail(db *gorm.DB, a actor, kind, id string) (map[string]any, error) {
	base, err := learningSource(db, a, kind)
	if err != nil {
		return nil, err
	}
	rows, err := directoryRows(base.Where("d.id=?", id))
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, command.ErrNotFound
	}
	row := rows[0]
	switch kind {
	case "courses":
		offerings, err := learningSource(db, a, "offerings")
		if err != nil {
			return nil, err
		}
		row["offerings"], err = directoryRows(offerings.Where("d.course_id=?", id).Order("d.teacher_name,d.id"))
		if err != nil {
			return nil, err
		}
	case "teachers":
		fields := "c.id,c.name,c.type,c.enabled,c.version,o.id AS offering_id"
		if LearningCreditsEnabled(db.Statement.Context) {
			fields += ",c.credits,c.credit_category"
		}
		sql := "SELECT " + fields + offeringJoins + " WHERE o.teacher_id=?"
		if !a.Admin {
			sql += " AND " + activeOffering
		}
		row["courses"], err = directoryRows(db.Table("(?) AS d", db.Raw(sql, id)).Order("d.name,d.id"))
		if err != nil {
			return nil, err
		}
	}
	return row, nil
}

// ReadLearning 在认证快照内读取目录、开课及本人风格评价。
func (s *Service) ReadLearning(ctx context.Context, token, rid, kind, id string, q LearningQuery, admin bool) (out any, err error) {
	defer s.done("learning.read."+kind, rid, time.Now(), &err)
	err = s.transaction(ctx, token, admin, false, func(db *gorm.DB, a actor) error {
		if id != "" {
			out, err = s.directoryDetail(db, a, kind, id)
		} else {
			if q.Limit <= 0 || q.Limit > 100 {
				return command.ErrInvalid
			}
			out, err = s.directoryPage(db, a, kind, q)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
