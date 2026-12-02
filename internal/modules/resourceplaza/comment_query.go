package resourceplaza

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

const commentBodyPurpose = "learning_offering_comment_body"

type commentReceipt struct {
	ID      string `json:"id"`
	Body    string `json:"body"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Version int64  `json:"version"`
}

type publicComment struct {
	ID          string    `json:"id"`
	Body        string    `json:"body"`
	PublishedAt time.Time `json:"published_at"`
	IsMine      bool      `json:"is_mine"`
	CanReport   bool      `json:"can_report"`
}

type commentFeed struct {
	Items       []publicComment `json:"items"`
	Total       int64           `json:"total"`
	NextCursor  *string         `json:"next_cursor"`
	MyComment   *commentReceipt `json:"my_comment"`
	CanPublish  bool            `json:"can_publish"`
	CanWithdraw bool            `json:"can_withdraw"`
}

func findComment(db *gorm.DB, id string, lock bool) (row entity.LearningOfferingComment, err error) {
	if lock {
		db = db.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err = db.Where("id=?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = command.ErrNotFound
	}
	return
}

func (s *Service) commentBody(db *gorm.DB, row entity.LearningOfferingComment) (body string, err error) {
	err = s.unsealApplication(db, commentBodyPurpose, row.ID, row.BodyCipher, &body)
	return
}

func (s *Service) commentReceipt(db *gorm.DB, row entity.LearningOfferingComment) (commentReceipt, error) {
	out := commentReceipt{ID: row.ID, Status: row.Status, Reason: row.Reason, Version: row.Version}
	if row.Status != "removed" && row.Status != "withdrawn" {
		var err error
		out.Body, err = s.commentBody(db, row)
		return out, err
	}
	return out, nil
}

// ReadComments 从同一可见集合和数据库快照读取公开条数、分页和本人回执。
func (s *Service) ReadComments(ctx context.Context, token, rid, offering string, query Query) (out any, err error) {
	defer s.done("learning.comment.list", rid, time.Now(), &err)
	if query.Limit <= 0 || query.Limit > 100 {
		return nil, command.ErrInvalid
	}
	err = s.transaction(ctx, token, false, false, func(db *gorm.DB, a actor) error {
		if _, e := s.visibleOffering(db, offering); e != nil {
			return e
		}
		var e error
		out, e = s.readCommentFeed(db, a, offering, query)
		return e
	})
	return out, err
}

func (s *Service) readCommentFeed(db *gorm.DB, a actor, offering string, q Query) (commentFeed, error) {
	out := commentFeed{Items: []publicComment{}}
	q.OfferingID = offering
	after, err := s.after(a, "learning.comment.list", q)
	if err != nil {
		return out, err
	}
	visible := func() *gorm.DB {
		return db.Model(&entity.LearningOfferingComment{}).
			Where("offering_id=? AND status='published'", offering).
			Where("EXISTS (SELECT 1 FROM public.accounts a WHERE a.id=author_id AND a.lifecycle='active')")
	}
	if err = visible().Count(&out.Total).Error; err != nil {
		return out, err
	}
	query := visible()
	if after.ID != "" {
		query = query.Where("(published_at,id)<(?,?::uuid)", after.At, after.ID)
	}
	var rows []entity.LearningOfferingComment
	if err = query.Order("published_at DESC,id DESC").Limit(q.Limit + 1).Find(&rows).Error; err != nil {
		return out, err
	}
	if len(rows) > q.Limit {
		rows = rows[:q.Limit]
		last := rows[len(rows)-1]
		out.NextCursor, err = s.next(a, "learning.comment.list", q, cursor{ID: last.ID, At: *last.PublishedAt})
		if err != nil {
			return out, err
		}
	}
	for _, row := range rows {
		body, e := s.commentBody(db, row)
		if e != nil {
			return out, e
		}
		mine := row.AuthorID == a.ID
		out.Items = append(out.Items, publicComment{row.ID, body, *row.PublishedAt, mine, !mine && !a.Muted})
	}
	out.CanPublish = !a.Muted
	if q.Cursor != "" {
		return out, nil
	}
	var mine entity.LearningOfferingComment
	err = db.Where("offering_id=? AND author_id=?", offering, a.ID).
		Order("(status IN ('pending','published')) DESC,created_at DESC,id DESC").Take(&mine).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	receipt, err := s.commentReceipt(db, mine)
	out.MyComment = &receipt
	out.CanWithdraw = mine.Status == "pending" || mine.Status == "published"
	out.CanPublish = !a.Muted && !out.CanWithdraw
	return out, err
}
