package resourceplaza

import (
	"encoding/json"
	"strings"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

type applicationSource struct {
	Name        string `json:"name,omitempty"`
	Note        string `json:"note,omitempty"`
	NameChecked bool   `json:"name_checked,omitempty"`
}

func (s *Service) sealApplication(db *gorm.DB, r *entity.LearningApplication, f ApplicationFacts, src applicationSource) error {
	if src.Name != "" || src.Note != "" {
		// 检测结论和不可变原文一起绑定到本申请，旧密文缺少标记时仍需显式检测。
		encrypted, e := s.encrypt(db.Statement.Context, "learning_application_source", r.ID, 1, src)
		if e != nil {
			return e
		}
		r.SourceCipher = encrypted
	}
	// 数字、枚举和公开引用快照用于比对。学生输入的姓名、课程名称与说明存入绑定申请的密文。
	f.Name = ""
	var err error
	r.Facts, err = json.Marshal(f)
	return err
}

func (s *Service) unsealApplication(db *gorm.DB, purpose, id string, raw json.RawMessage, dest any) error {
	if len(raw) == 0 {
		return nil
	}
	var env securedata.Envelope
	if json.Unmarshal(raw, &env) != nil {
		return command.ErrUnavailable
	}
	cleartext, e := s.codec.Decrypt(db.Statement.Context, securedata.Binding{Purpose: purpose, ObjectID: id, Version: 1}, env)
	if e != nil {
		return e
	}
	defer clear(cleartext)
	return json.Unmarshal(cleartext, dest)
}

func (s *Service) applicationFacts(db *gorm.DB, r entity.LearningApplication) (appRow, string, error) {
	f, e := factsWire(r)
	if e != nil {
		return nil, "", e
	}
	var src applicationSource
	if e = s.unsealApplication(db, "learning_application_source", r.ID, r.SourceCipher, &src); e != nil {
		return nil, "", e
	}
	if src.Name != "" {
		f["name"] = src.Name
	}
	return f, src.Note, nil
}

// searchApplications 在授权范围按固定大小批读，解密匹配名称后再计数，保证分页及末页收敛。
// 正式引用搜索先按明文字段收窄，原始姓名不另建可逆的模糊检索副本。
func (s *Service) searchApplications(db, base *gorm.DB, a actor, q ApplicationQuery) (any, error) {
	const batchSize = 100
	needle := strings.ToLower(q.Q)
	base = base.Where("kind NOT IN ('offering','course_credit') OR strpos(lower(coalesce(facts->>'teacher_name','') || ' ' || coalesce(facts->>'course_name','')),lower(?))>0", q.Q)
	var after *entity.LearningApplication
	var total int64
	selected := make([]entity.LearningApplication, 0, q.Limit)
	last := make([]entity.LearningApplication, 0, q.Limit)
	for {
		query := base.Session(&gorm.Session{})
		if after != nil {
			query = query.Where("(submitted_at,id)<(?,?::uuid)", after.SubmittedAt, after.ID)
		}
		var rows []entity.LearningApplication
		if e := query.Order("submitted_at DESC,id DESC").Limit(batchSize).Find(&rows).Error; e != nil {
			return nil, e
		}
		for _, r := range rows {
			if r.Kind != "offering" && r.Kind != "course_credit" {
				var src applicationSource
				if e := s.unsealApplication(db, "learning_application_source", r.ID, r.SourceCipher, &src); e != nil {
					return nil, e
				}
				if !strings.Contains(strings.ToLower(src.Name), needle) {
					continue
				}
			}
			if total%int64(q.Limit) == 0 {
				last = last[:0]
			}
			last = append(last, r)
			if total/int64(q.Limit)+1 == int64(q.Page) {
				selected = append(selected, r)
			}
			total++
		}
		if len(rows) < batchSize {
			break
		}
		after = &rows[len(rows)-1]
	}
	meta := command.PageAt(total, q.Page, q.Limit)
	if meta.Page != q.Page {
		selected = last
	}
	items := make([]any, 0, len(selected))
	for _, r := range selected {
		row, e := s.applicationProjection(db, a, r, false)
		if e != nil {
			return nil, e
		}
		items = append(items, row)
	}
	return resourcePage(items, nil, meta), nil
}
