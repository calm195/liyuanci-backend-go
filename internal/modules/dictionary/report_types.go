package dictionary

import (
	"context"
	"encoding/json"
	"errors"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// ReportType 是运营维护的举报类型，停用后仍在后台保留名称。
type ReportType struct {
	Scope     string `json:"scope"`
	SortOrder int    `json:"sort_order"`
	Code      string `json:"code"`
	Label     string `json:"label"`
	Published bool   `json:"published"`
}

// CourseOnly 标识仅新版课程短评使用的原因。
func (r ReportType) CourseOnly() bool { return r.Scope == entity.LearningCourseCommentKind }

// ReportTypesSnapshot 与展示字典共享发布版本和审计顺序。
type ReportTypesSnapshot struct {
	Version int64        `json:"version"`
	Items   []ReportType `json:"items"`
}

// SaveReportTypeInput 用明确发布状态创建或更新举报类型，代码保持稳定。
type SaveReportTypeInput struct {
	Scope           string `json:"scope,omitempty"`
	SortOrder       *int   `json:"sort_order,omitempty"`
	ExpectedVersion int64  `json:"expected_version"`
	Label           string `json:"label"`
	Published       *bool  `json:"published"`
}

func reportTypes(ctx context.Context, db *gorm.DB) (out ReportTypesSnapshot, err error) {
	h, err := head(ctx, db, "SHARE")
	if err != nil {
		return out, err
	}
	var items []entity.ReportType
	if err = db.WithContext(ctx).Order("scope,sort_order,code").Find(&items).Error; err != nil {
		return out, err
	}
	out.Version = h.Version
	out.Items = make([]ReportType, 0, len(items))
	for _, item := range items {
		out.Items = append(out.Items, reportTypeItem(item))
	}
	return out, nil
}

func reportTypeItem(item entity.ReportType) ReportType {
	return ReportType{Code: item.Code, Label: item.Label, Published: item.Published, Scope: item.Scope, SortOrder: item.SortOrder}
}

// CheckReportType 在举报事务中与字典发布互斥。学生数据库角色仅需读取字典，
// 通过共享事务咨询锁等待并发停用完成，再按目标、客户端协议与兼容策略复核。
func CheckReportType(ctx context.Context, tx *gorm.DB, code, target, reasonScope string) error {
	db := tx.WithContext(ctx)
	if err := db.Exec("SELECT pg_advisory_xact_lock_shared(624109183)").Error; err != nil {
		return err
	}
	var item entity.ReportType
	err := db.Where("code=? AND published", code).Take(&item).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return command.ErrInvalid
	}
	if err != nil {
		return err
	}
	if target == entity.LearningCourseCommentKind && (item.Scope != target || reasonScope != target) {
		return command.ErrInvalid
	}
	if item.Scope == target {
		return nil
	}
	if item.Scope != entity.GeneralReportScope || reasonScope != "" {
		return command.ErrInvalid
	}
	if target == entity.LearningOfferingCommentKind {
		var policy entity.DisplayDictionary
		if err := db.Where("id=1").Take(&policy).Error; err != nil {
			return err
		}
		if policy.StrictCourseReports {
			return command.ErrClientUpgradeRequired
		}
	}
	return nil
}

// reportWriteHead 先串行化类型维护，再取得与其他运营字典共用的发布版本。
func reportWriteHead(ctx context.Context, tx *gorm.DB) (entity.DisplayDictionary, error) {
	if err := tx.WithContext(ctx).Exec("SELECT pg_advisory_xact_lock(624109183)").Error; err != nil {
		return entity.DisplayDictionary{}, err
	}
	return head(ctx, tx, "UPDATE")
}

// ReadReportTypes 只向有效后台会话返回包含停用项的运营字典。
func (s *Service) ReadReportTypes(ctx context.Context, token, rid string) (out ReportTypesSnapshot, err error) {
	err = s.readAdmin(ctx, token, rid, func(db *gorm.DB) error {
		var e error
		out, e = reportTypes(db.Statement.Context, db)
		return e
	})
	if err != nil {
		out = ReportTypesSnapshot{}
	}
	return out, err
}

// SaveReportType 直接维护现有业务表，不复制为展示字典，提交即对后续举报生效。
func (s *Service) SaveReportType(ctx context.Context, token, key, rid, code string, input SaveReportTypeInput) (out ReportTypesSnapshot, err error) {
	if !validReportTypeInput(code, input) {
		return out, command.ErrInvalid
	}
	definition := command.Definition{
		Kind:         "dictionary.report_type.save",
		Method:       "PUT",
		ResourcePath: "/api/v1/admin/report-types/" + code,
		ActorKind:    "admin",
		AllowedRoles: []string{"super_admin"},
		Discover: func(context.Context, *gorm.DB, command.Subject) (command.Discovery, error) {
			return command.Discovery{}, nil
		},
		Authorize: func(ctx context.Context, tx *command.Tx) error {
			_, e := reportWriteHead(ctx, tx.DB())
			return e
		},
		Apply: func(ctx context.Context, tx *command.Tx) (string, error) {
			h, e := head(ctx, tx.DB(), "")
			if e != nil {
				return "", e
			}
			if h.Version != input.ExpectedVersion {
				return "", command.ErrVersionConflict
			}
			var item entity.ReportType
			e = tx.DB().WithContext(ctx).Where("code=?", code).Take(&item).Error
			if e != nil && !errors.Is(e, gorm.ErrRecordNotFound) {
				return "", e
			}
			if item.Code != "" && (input.Scope != "" && item.Scope != input.Scope || input.Scope == "" && item.Scope == entity.LearningCourseCommentKind) {
				return "", command.ErrInvalid
			}
			before, e := json.Marshal(reportTypeItem(item))
			if e != nil {
				return "", e
			}
			if input.Scope != "" {
				item.Scope = input.Scope
				item.SortOrder = *input.SortOrder
			}
			item.Code, item.Label, item.Published = code, input.Label, *input.Published
			if e = tx.DB().WithContext(ctx).Save(&item).Error; e != nil {
				return "", e
			}
			if e = tx.DB().WithContext(ctx).Model(&entity.DisplayDictionary{}).Where("id=1").Update("version", h.Version+1).Error; e != nil {
				return "", e
			}
			after, e := json.Marshal(reportTypeItem(item))
			if e != nil {
				return "", e
			}
			actorID := tx.Actor().ID
			e = tx.DB().WithContext(ctx).Create(&entity.DisplayDictionaryAction{Version: h.Version + 1, ActorID: &actorID, Before: before, After: after, At: tx.Now()}).Error
			return "00000000-0000-4000-8000-000000000001", e
		},
		Resolve: func(ctx context.Context, tx *command.Tx, _ string) error {
			var e error
			out, e = reportTypes(ctx, tx.DB())
			return e
		},
	}
	_, err = s.engine.Execute(ctx, definition, command.Input{Token: token, IdempotencyKey: key, RequestID: rid, Request: input})
	if err != nil {
		out = ReportTypesSnapshot{}
	}
	return out, err
}

// validReportTypeInput 保留历史大写与连字符代码，长度遵循既有举报契约。
func validReportTypeInput(code string, input SaveReportTypeInput) bool {
	if (input.Scope == "") != (input.SortOrder == nil) || input.SortOrder != nil && (*input.SortOrder < 0 || *input.SortOrder > 2147483647) {
		return false
	}
	switch input.Scope {
	case "", entity.GeneralReportScope, entity.LearningOfferingCommentKind, entity.LearningCourseCommentKind:
	default:
		return false
	}
	if len(code) == 0 || len(code) > 32 || input.Published == nil {
		return false
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return false
		}
	}
	return validDisplayFields(input.ExpectedVersion, input.Label)
}
