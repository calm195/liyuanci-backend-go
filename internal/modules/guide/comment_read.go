package guide

import (
	"context"
	"errors"
	"slices"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// Comment 是攻略中完整评论或保留楼层的占位。
type Comment struct {
	AvatarURL string `json:"avatar_url,omitempty"`

	Tombstone        bool      `json:"tombstone,omitempty"`
	ID               string    `json:"id"`
	RootID           *string   `json:"root_id,omitempty"`
	Body             *string   `json:"body"`
	Author           Author    `json:"author"`
	AuthorUnverified bool      `json:"author_unverified"`
	ReplyToLabel     string    `json:"reply_to_label,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	ReplyCount       int64     `json:"reply_count"`
	CanWithdraw      bool      `json:"can_withdraw"`
	Status           string    `json:"status"`
}

// 只有仍可公开的根或曾公开且安全撤回的根能承载子回复。
const readableRootCondition = `(c.root_id IS NULL OR EXISTS (
 SELECT 1 FROM public.community_guide_comments rr
 JOIN public.accounts ra ON ra.id=rr.author_id AND ra.lifecycle='active'
 WHERE rr.id=c.root_id AND rr.guide_id=c.guide_id AND rr.root_id IS NULL
 AND rr.status IN ('approved','withdrawn') AND NOT rr.hidden AND rr.published_at IS NOT NULL))`

const visibleCommentCondition = readableRootCondition + ` AND
	c.status='approved' AND NOT c.hidden AND c.published_at IS NOT NULL
	AND EXISTS (SELECT 1 FROM public.accounts a WHERE a.id=c.author_id AND a.lifecycle='active')`

func allGuideComments(db *gorm.DB, guideID string) *gorm.DB {
	return db.Table("public.community_guide_comments AS c").Where("c.guide_id=?", guideID)
}

func visibleCommentQuery(db *gorm.DB, guideID string) *gorm.DB {
	return allGuideComments(db, guideID).Where(visibleCommentCondition)
}

func commentPublicRows(db *gorm.DB, guideID, root string) *gorm.DB {
	if root != "" {
		return visibleCommentQuery(db, guideID).Where("c.root_id=?", root)
	}
	return allGuideComments(db, guideID).Where("c.root_id IS NULL AND c.published_at IS NOT NULL").
		Where("(" + visibleCommentCondition + `) OR (c.status='withdrawn' AND NOT c.hidden
 AND EXISTS (SELECT 1 FROM public.accounts owner WHERE owner.id=c.author_id AND owner.lifecycle='active')
 AND EXISTS (
			SELECT 1 FROM public.community_guide_comments r
			JOIN public.accounts a ON a.id=r.author_id AND a.lifecycle='active'
			WHERE r.root_id=c.id AND r.guide_id=c.guide_id
			AND r.status='approved' AND NOT r.hidden AND r.published_at IS NOT NULL))`)
}

func commentAccount(row entity.CommunityGuideComment) string {
	if row.AuthorID == nil {
		return ""
	}
	return *row.AuthorID
}

func projectPublicComment(db *gorm.DB, row entity.CommunityGuideComment, reader string) (Comment, error) {
	out := Comment{
		ID: row.ID, RootID: row.RootID, CreatedAt: *row.PublishedAt,
		Author: Author{Label: "不可见的评论"}, Status: "unavailable",
	}
	if row.RootID == nil {
		err := visibleCommentQuery(db, row.GuideID).Where("c.root_id=?", row.ID).Count(&out.ReplyCount).Error
		if err != nil {
			return out, err
		}
	}
	if row.Status == "withdrawn" {
		out.Status = "withdrawn"

		out.Tombstone = command.CommentExperience(db.Statement.Context)
		return out, nil
	}
	if row.Status != "approved" || row.Hidden {
		return out, nil
	}
	author, unverified, err := authorProjection(db, commentAccount(row))
	if errors.Is(err, command.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Author, out.AuthorUnverified = author, unverified
	out.AvatarURL = contentquery.CommentAvatar(db.Statement.Context, db, commentAccount(row), row.CommentExperience)
	out.Body, out.CanWithdraw, out.Status = &row.Body, reader != "" && commentAccount(row) == reader, "approved"
	if row.ReplyToCommentID != nil {
		out.ReplyToLabel = "不可见的评论"
		var target entity.CommunityGuideComment
		err = visibleCommentQuery(db, row.GuideID).Where("c.id=?", *row.ReplyToCommentID).Take(&target).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		targetAuthor, _, err := authorProjection(db, commentAccount(target))
		if err == nil {
			out.ReplyToLabel = targetAuthor.Label
		} else if !errors.Is(err, command.ErrNotFound) {
			return out, err
		}
	}
	return out, nil
}

func publicCommentScope(guideID, root, reader string, backwards bool) string {
	direction := "next"
	if backwards {
		direction = "before"
	}
	return "comment/public/" + direction + "/" + guideID + "/" + root + "/" + reader
}

func (s *Service) decodeCommentCursor(value, guideID, root, reader string) (point cursor, backwards bool, err error) {
	point, err = s.decodeCursor(value, publicCommentScope(guideID, root, reader, false))
	if err == nil {
		return point, false, nil
	}
	point, err = s.decodeCursor(value, publicCommentScope(guideID, root, reader, true))
	return point, true, err
}

func (s *Service) commentBounds(query *gorm.DB, guideID, root, actor string, rows []entity.CommunityGuideComment) (before, after string, err error) {
	if len(rows) == 0 {
		return "", "", nil
	}
	first, last := rows[0], rows[len(rows)-1]
	var found []string
	probe := query.Session(&gorm.Session{}).Where("(c.published_at,c.id) < (?,?::uuid)", *first.PublishedAt, first.ID).
		Limit(1).Pluck("c.id", &found)
	if probe.Error != nil {
		return "", "", probe.Error
	}
	if probe.RowsAffected > 0 {
		before = s.encodeCursor(cursor{Scope: publicCommentScope(guideID, root, actor, true), At: *first.PublishedAt, ID: first.ID})
	}
	probe = query.Session(&gorm.Session{}).Where("(c.published_at,c.id) > (?,?::uuid)", *last.PublishedAt, last.ID).
		Limit(1).Pluck("c.id", &found)
	if probe.Error != nil {
		return "", "", probe.Error
	}
	if probe.RowsAffected > 0 {
		after = s.encodeCursor(cursor{Scope: publicCommentScope(guideID, root, actor, false), At: *last.PublishedAt, ID: last.ID})
	}
	return
}

func (s *Service) publicCommentRead(ctx context.Context, token, rid, guideID string, read func(*gorm.DB, string) error) error {
	reader, err := s.readActor(ctx, token, rid)
	if err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if _, err := guideRow(db, guideID, "", true, false); err != nil {
			return err
		}
		if reader != "" {
			if _, _, err := authorProjection(db, reader); err != nil {
				return err
			}
		}
		return read(db, reader)
	}, publicReadSnapshot)
}

// ListComments 列出根楼或指定楼层的回复，窗口游标可以向前补齐记录。
func (s *Service) ListComments(ctx context.Context, token, rid, guideID, root, value string, limit int) (out Page[Comment], err error) {
	return s.listCommentPage(ctx, token, rid, guideID, root, value, limit, nil)
}

// CommentThread 在同一事务核对根楼和回复，避免两次读取之间发生撤回。
func (s *Service) CommentThread(ctx context.Context, token, rid, guideID, rootID string) (out contentquery.CommentThread[Comment], err error) {
	if !validID(rootID) {
		return out, command.ErrInvalid
	}
	page, err := s.listCommentPage(ctx, token, rid, guideID, rootID, "", 20, &out.Root)
	if err != nil {
		return out, err
	}
	out.Replies = page.Items
	out.RepliesAfterCursor = page.NextCursor
	return out, nil
}

func (s *Service) listCommentPage(ctx context.Context, token, rid, guideID, root, value string, limit int, rootOut *Comment) (out Page[Comment], err error) {
	if !validID(guideID) || (root != "" && !validID(root)) || limit < 1 || limit > 50 {
		return out, command.ErrInvalid
	}
	err = s.publicCommentRead(ctx, token, rid, guideID, func(db *gorm.DB, reader string) error {
		if root != "" {
			var parent entity.CommunityGuideComment
			err := commentPublicRows(db, guideID, "").Where("c.id=?", root).Take(&parent).Error
			if err != nil {
				return missing(err)
			}
			if rootOut != nil {
				*rootOut, err = projectPublicComment(db, parent, reader)
				if err != nil {
					return err
				}
			}
		}
		base := commentPublicRows(db, guideID, root)
		query := base.Session(&gorm.Session{})
		backwards := false
		if value != "" {
			point, before, err := s.decodeCommentCursor(value, guideID, root, reader)
			if err != nil {
				return err
			}
			backwards = before
			if backwards {
				query = query.Where("(c.published_at,c.id)<(?,?::uuid)", point.At, point.ID)
			} else {
				query = query.Where("(c.published_at,c.id)>(?,?::uuid)", point.At, point.ID)
			}
		}
		order := "c.published_at ASC,c.id ASC"
		if backwards {
			order = "c.published_at DESC,c.id DESC"
		}
		var rows []entity.CommunityGuideComment
		if err := query.Order(order).Limit(limit + 1).Scan(&rows).Error; err != nil {
			return err
		}
		if len(rows) > limit {
			rows = rows[:limit]
			last := rows[limit-1]
			out.NextCursor = s.encodeCursor(cursor{
				Scope: publicCommentScope(guideID, root, reader, backwards), At: *last.PublishedAt, ID: last.ID,
			})
		}
		if backwards {
			slices.Reverse(rows)
		}
		out.Items = make([]Comment, 0, len(rows))
		db = db.WithContext(contentquery.WithCommentAuthors(db.Statement.Context, db, rows, commentAccount))
		for _, row := range rows {
			item, err := projectPublicComment(db, row, reader)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, item)
		}
		return nil
	})
	return
}

// CommentLocation 在仍可公开访问的攻略中定位本人的已受理发言。
func (s *Service) CommentLocation(ctx context.Context, token, rid, guideID, id string) (out contentquery.CommentLocation[Comment], err error) {
	if !validID(guideID) || !validID(id) {
		return out, command.ErrInvalid
	}
	if token == "" {
		return out, command.ErrUnauthenticated
	}
	err = s.publicCommentRead(ctx, token, rid, guideID, func(db *gorm.DB, reader string) error {
		target, err := commentRow(db, guideID, id, false)
		if err != nil || commentAccount(target) != reader {
			if err != nil {
				return err
			}
			return command.ErrNotFound
		}
		out.State = "closed"
		if target.Status == "pending" {
			out.State = "pending"
			return nil
		}
		if target.Status != "approved" || target.Hidden || target.PublishedAt == nil {
			return nil
		}
		root := target
		if target.RootID != nil {
			root = entity.CommunityGuideComment{}
			err := commentPublicRows(db, guideID, "").Where("c.id=?", *target.RootID).Take(&root).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
		}
		publicRoot, err := projectPublicComment(db, root, reader)
		if err != nil {
			return err
		}
		out.Root, out.State, out.Section, out.RootID, out.TargetID = &publicRoot, "visible", "comments", root.ID, target.ID
		out.BeforeCursor, out.AfterCursor, err = s.commentBounds(commentPublicRows(db, guideID, ""), guideID, "", reader, []entity.CommunityGuideComment{root})
		if err != nil || target.RootID == nil {
			return err
		}
		base := commentPublicRows(db, guideID, root.ID)
		replies, err := commentReplyWindow(base, target)
		if err != nil {
			return err
		}
		db = db.WithContext(contentquery.WithCommentAuthors(db.Statement.Context, db, replies, commentAccount))
		for _, row := range replies {
			item, err := projectPublicComment(db, row, reader)
			if err != nil {
				return err
			}
			out.Replies = append(out.Replies, item)
		}
		out.RepliesBeforeCursor, out.RepliesAfterCursor, err = s.commentBounds(base, guideID, root.ID, reader, replies)
		return err
	})
	return
}

func commentReplyWindow(base *gorm.DB, target entity.CommunityGuideComment) ([]entity.CommunityGuideComment, error) {
	var before, after []entity.CommunityGuideComment
	err := base.Session(&gorm.Session{}).Where("(c.published_at,c.id)<(?,?::uuid)", *target.PublishedAt, target.ID).
		Order("c.published_at DESC,c.id DESC").Limit(4).Scan(&before).Error
	if err != nil {
		return nil, err
	}
	err = base.Session(&gorm.Session{}).Where("(c.published_at,c.id)>(?,?::uuid)", *target.PublishedAt, target.ID).
		Order("c.published_at ASC,c.id ASC").Limit(4).Scan(&after).Error
	if err != nil {
		return nil, err
	}
	slices.Reverse(before)
	return slices.Concat(before, []entity.CommunityGuideComment{target}, after), nil
}

// HistoryComment 仅返回本人可读字段，标题取公开快照，隐藏和已失效引用不补正文。
func HistoryComment(db *gorm.DB, owner, id string, muted bool) (row entity.CommunityGuideComment, title string, visible, withdraw bool, err error) {
	if err = db.Where("id=? AND author_id=?", id, owner).Take(&row).Error; err != nil {
		return
	}
	parent, e := guideRow(db, row.GuideID, "", false, false)
	if e != nil && !errors.Is(e, command.ErrNotFound) {
		err = e
		return
	}
	withdraw = e == nil && !muted && (row.Status == "pending" || row.Status == "approved")
	if row.Status == "closed" {
		row.Status, row.Body, row.Reason = "unavailable", "", ""
		return
	}
	if row.Status == "withdrawn" {
		row.Body = ""
		return
	}
	if e != nil || parent.Hidden || parent.PublicAttempt == nil || row.Hidden {
		row.Body, row.Reason, row.Status = "", "", "unavailable"
		return
	}
	if row.Status == "approved" {
		var count int64
		if err = visibleCommentQuery(db, row.GuideID).Where("c.id=?", id).Count(&count).Error; err != nil {
			return
		}
		if count == 0 {
			row.Body, row.Reason, row.Status = "", "", "unavailable"
			return
		}
		visible = true
	}
	attempt, e := attemptRow(db, *parent.PublicAttempt, false)
	if e != nil {
		err = e
		return
	}
	title = attempt.Title
	return
}
