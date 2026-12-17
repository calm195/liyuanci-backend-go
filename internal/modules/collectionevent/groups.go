package collectionevent

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// SubmissionGroup 保留最近一稿的受理快照，不关联活动的当前公开状态。
type SubmissionGroup struct {
	EventID            string    `json:"event_id"`
	EventTitleAtAccept string    `json:"event_title_at_accept"`
	AcceptedAt         time.Time `json:"accepted_at"`
	Status             string    `json:"status"`
	Count              int64     `json:"count"`
	GroupToken         string    `json:"group_token" gorm:"-"`
}

// MyGroups 在时间上界内按活动聚合，再对组分页。只给当前账号签发组内凭据。
func (s *Service) MyGroups(ctx context.Context, token, rid, next string, limit int) (out Page[SubmissionGroup], err error) {
	err = s.readStudent(ctx, token, rid, func(db *gorm.DB, id string) error {
		var e error
		out, e = s.submissionGroups(db, id, next, limit)
		return e
	})
	return out, err
}

func (s *Service) submissionGroups(db *gorm.DB, id, next string, limit int) (out Page[SubmissionGroup], e error) {
	if limit < 1 || limit > 50 {
		return out, command.ErrInvalid
	}
	scope := "groups:" + id
	var cut time.Time
	var after cursor
	if next != "" {
		after, e = s.decodeCursor(next, scope)
		if e != nil || after.Cutoff == nil {
			return out, command.ErrInvalid
		}
		cut = *after.Cutoff
	} else if cut, e = databaseTime(db); e != nil {
		return out, e
	}
	groups := submissionQuery(db).Select("DISTINCT ON(event_id) event_id,event_title_at_accept,accepted_at,status,count(*) OVER(PARTITION BY event_id) AS count").
		Where("account_id=? AND accepted_at<=?", id, cut).Order("event_id,accepted_at DESC,id DESC")
	q := db.Table("(?) AS groups", groups)
	if next != "" {
		q = q.Where("(accepted_at,event_id)<(?,?)", after.At, after.ID)
	}
	out.Items = []SubmissionGroup{}
	if e = q.Order("accepted_at DESC,event_id DESC").Limit(limit + 1).Scan(&out.Items).Error; e != nil {
		return out, e
	}
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
		last := out.Items[limit-1]
		out.NextCursor = s.encodeCursor(cursor{Scope: scope, Cutoff: &cut, At: last.AcceptedAt, ID: last.EventID})
	}
	for i := range out.Items {
		r := &out.Items[i]
		r.GroupToken = s.encodeCursor(cursor{Scope: "group:" + id, At: cut, ID: r.EventID})
	}
	return out, nil
}

// MyGroupSubmissions 校验凭据绑定的本人、活动和截止时间，拒绝跨组翻页。
func (s *Service) MyGroupSubmissions(ctx context.Context, token, rid, eventID, groupToken, next string, limit int) (out Page[Submission], err error) {
	err = s.readStudent(ctx, token, rid, func(db *gorm.DB, id string) error {
		point, e := s.decodeCursor(groupToken, "group:"+id)
		if e != nil || point.ID != eventID {
			return command.ErrInvalid
		}
		q := submissionQuery(db).Where("account_id=? AND event_id=? AND accepted_at<=?", id, eventID, point.At)
		out, e = s.listSubmissions(q, "group-items:"+id+":"+groupToken, next, limit)
		return e
	})
	return out, err
}
