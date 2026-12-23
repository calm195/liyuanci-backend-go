package whisper

import (
	"context"

	"gorm.io/gorm"
)

// publicSchoolNotice 按本轮审批记录投影提示，兼容仍保存旧提示码的已发布版本。
func publicSchoolNotice(ctx context.Context, db *gorm.DB, schoolRelated bool, kind, id, registryID string, version int64, taskID *string) ([]string, *string, error) {
	if !schoolRelated {
		return []string{}, nil, nil
	}
	if p := postsFrom(ctx); p != nil && kind == "whisper_post" {
		if p.flags[id].Reviewed {
			return []string{}, nil, nil
		}
	} else if taskID != nil {
		var approved bool
		err := db.WithContext(ctx).Raw(`SELECT EXISTS (
			SELECT 1 FROM public.moderation_tasks t JOIN public.content_registry c ON c.id=t.content_id
			WHERE t.id=? AND c.id=? AND c.kind=? AND c.entity_id=? AND c.content_version=?
			  AND t.content_version=c.content_version AND t.status='approved' AND t.decision='approved' AND t.reviewer_id IS NOT NULL
		)`, *taskID, registryID, kind, id, version).Scan(&approved).Error
		if err != nil {
			return nil, nil, err
		}
		if approved {
			return []string{}, nil, nil
		}
	}
	notice := "未经证实"
	return []string{"UNVERIFIED_SCHOOL"}, &notice, nil
}
