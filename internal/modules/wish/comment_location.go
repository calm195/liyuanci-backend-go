package wish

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

func (s *Service) commentListScope(actor, wishID, kind, root string, own bool) string {
	return "wish.comments/" + s.commentDigest(struct {
		Actor, Wish, Kind, Root string
		Own                     bool
	}{actor, wishID, kind, root, own})
}

func (s *Service) commentLocationCursor(scope string, row entity.WishComment, before bool) string {
	return s.encodeCursor(pageCursor{Scope: scope, ID: row.ID, PublishedAt: *row.PublishedAt, Backward: before})
}

// CommentLocation 在当前父版本中定位本人评论、楼层或作者补充。
func (s *Service) CommentLocation(ctx context.Context, token, rid, wishID, id string) (out contentquery.CommentLocation[Comment], err error) {
	defer s.queryDone("wish.comment.location", rid, time.Now(), &err)
	if !validWishID(wishID) || !validWishID(id) {
		return out, command.ErrInvalid
	}
	err = s.readTransaction(ctx, func(db *gorm.DB, now time.Time) error {
		actor, err := currentReader(ctx, db, token, now)
		if err != nil {
			return err
		}
		parent, err := readAggregate(ctx, db, wishID, false)
		if err != nil {
			return err
		}
		if _, err = s.publicContent(ctx, rid, now, parent); err != nil {
			return err
		}
		row, _, err := loadWishComment(ctx, db, id)
		if err != nil {
			return err
		}
		if row.WishID != wishID || row.AuthorID != actor {
			return command.ErrNotFound
		}
		out.State = "closed"
		if !contentquery.MatchesCommentVersion(ctx, row.ContentVersion) {
			return nil
		}
		if row.ParentContentVersion != parent.row.CurrentContentVersion {
			return nil
		}
		if row.Status == "pending_scan" || row.Status == "pending_review" {
			out.State = "pending"
			return nil
		}
		if row.Status != "published" || row.PublishedAt == nil {
			return nil
		}
		current, err := s.projectComment(ctx, db, id, actor, false, now)
		if errors.Is(err, command.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		root := current
		rootRow := row
		if row.RootCommentID != nil {
			rootRow, _, err = loadWishComment(ctx, db, *row.RootCommentID)
			if err != nil {
				return err
			}
			root, err = s.projectComment(ctx, db, rootRow.ID, actor, false, now)
			if errors.Is(err, command.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
		}
		out.Section = "comments"
		if row.Kind == "author_supplement" {
			out.Section = "supplements"
		}
		if command.CommentExperience(ctx) {
			out.ParentContentVersion = row.ParentContentVersion
		}
		out.State, out.Root, out.RootID, out.TargetID = "visible", &root, root.ID, id
		rootScope := s.commentListScope(actor, wishID, row.Kind, "", false)
		rootScope = contentquery.CommentScope(rootScope, row.ParentContentVersion, command.CommentExperience(ctx))
		rootQuery := db.Model(&entity.WishComment{}).Where("wish_id=? AND parent_content_version=? AND kind=? AND root_comment_id IS NULL AND published_at IS NOT NULL", wishID, row.ParentContentVersion, row.Kind)
		if out.BeforeCursor, out.AfterCursor, err = s.commentLocationBounds(rootQuery, rootScope, rootRow, rootRow); err != nil {
			return err
		}
		if row.RootCommentID == nil {
			return nil
		}
		replyQuery := db.Model(&entity.WishComment{}).Where("wish_id=? AND parent_content_version=? AND root_comment_id=? AND published_at IS NOT NULL", wishID, row.ParentContentVersion, root.ID)
		replies, err := wishReplyWindow(replyQuery, row)
		if err != nil {
			return err
		}
		replyScope := s.commentListScope(actor, wishID, row.Kind, root.ID, false)
		replyScope = contentquery.CommentScope(replyScope, row.ParentContentVersion, command.CommentExperience(ctx))
		out.RepliesBeforeCursor, out.RepliesAfterCursor, err = s.commentLocationBounds(replyQuery, replyScope, replies[0], replies[len(replies)-1])
		if err != nil {
			return err
		}
		ctx = contentquery.WithCommentAuthors(ctx, db, replies, func(row entity.WishComment) string { return row.AuthorID })
		for _, candidate := range replies {
			if candidate.ID == id {
				out.Replies = append(out.Replies, current)
				continue
			}
			item, e := s.projectComment(ctx, db, candidate.ID, actor, false, now)
			if errors.Is(e, command.ErrNotFound) {
				continue
			}
			if e != nil {
				return e
			}
			out.Replies = append(out.Replies, item)
		}
		return nil
	})
	return
}

func (s *Service) commentLocationBounds(q *gorm.DB, scope string, first, last entity.WishComment) (before, after string, err error) {
	earlier := q.Session(&gorm.Session{}).Where("(published_at,id)<(?,?::uuid)", *first.PublishedAt, first.ID).Limit(1).Pluck("id", &[]string{})
	if earlier.Error != nil {
		return "", "", earlier.Error
	}
	if earlier.RowsAffected != 0 {
		before = s.commentLocationCursor(scope, first, true)
	}
	later := q.Session(&gorm.Session{}).Where("(published_at,id)>(?,?::uuid)", *last.PublishedAt, last.ID).Limit(1).Pluck("id", &[]string{})
	if later.Error != nil {
		return "", "", later.Error
	}
	if later.RowsAffected != 0 {
		after = s.commentLocationCursor(scope, last, false)
	}
	return
}

func wishReplyWindow(q *gorm.DB, anchor entity.WishComment) ([]entity.WishComment, error) {
	var before, after []entity.WishComment
	err := q.Session(&gorm.Session{}).Where("(published_at,id)<(?,?::uuid)", *anchor.PublishedAt, anchor.ID).Order("published_at DESC,id DESC").Limit(4).Find(&before).Error
	if err != nil {
		return nil, err
	}
	err = q.Session(&gorm.Session{}).Where("(published_at,id)>(?,?::uuid)", *anchor.PublishedAt, anchor.ID).Order("published_at ASC,id ASC").Limit(4).Find(&after).Error
	if err != nil {
		return nil, err
	}
	slices.Reverse(before)
	return slices.Concat(before, []entity.WishComment{anchor}, after), nil
}
