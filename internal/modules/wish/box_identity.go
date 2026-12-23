package wish

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
)

type boxIdentitySource interface {
	TaskBoxIdentityTags(context.Context, *gorm.DB, []string, time.Time) (map[string]contentquery.TaskBoxTagState, error)
}

type boxLabelScope map[string]contentquery.TaskBoxTagState

// boxLabels 每页仅批量复核一次隐藏开关及有效标签，不查询当前个人昵称替换历史核准称呼。
func (s *Service) boxLabels(ctx context.Context, db *gorm.DB, rows []boxRow, now time.Time) (boxLabelScope, error) {
	source, ok := s.commentIdentities.(boxIdentitySource)
	if !ok {
		return nil, nil
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.NicknameVersion == nil && (row.Type == "task" || row.Type == "reply") {
			ids = append(ids, row.AuthorID)
		}
	}
	return source.TaskBoxIdentityTags(ctx, db, ids, now)
}

func (tags boxLabelScope) valid(author string, identity *contentquery.IdentityInput) bool {
	if identity == nil || identity.Tags == nil || *identity.Tags == (contentquery.CommentTags{}) {
		return false
	}
	entry, ok := tags[author]
	actual := entry.Tags
	t := identity.Tags
	return ok && (t.Campus == "" || t.Campus == actual.Campus) && (t.Gender == "" || t.Gender == actual.Gender) && (t.Grade == "" || t.Grade == actual.Grade)
}

// label 旧密文没有匿名模式凭据时保守脱敏。只有归属明确的审核昵称可沿用旧称呼。
func (tags boxLabelScope) label(row boxRow, p boxPayload) string {
	if row.Type != "task" && row.Type != "reply" {
		return p.Label
	}
	if row.NicknameVersion != nil {
		return p.Label
	}
	if p.Identity != nil && p.IdentityVersion == 1 {
		switch p.Identity.Mode {
		case "anonymous", "owner", "generic":
			return p.Label
		case "semi":
			if tags.valid(row.AuthorID, p.Identity) && !tags[row.AuthorID].Hidden {
				return p.Label
			}
		}
	}
	return "小鲤鱼"
}
