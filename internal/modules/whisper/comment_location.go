package whisper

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

func (s *Service) commentLocationCursor(scope string, row entity.WhisperComment, before bool) string {
	return s.encodeCursor(cursor{Scope: scope, ID: row.ID, At: *row.PublishedAt, Backward: before})
}

// CommentLocation 在当前可读的悄悄话中定位本人的公开评论。
func (s *Service) CommentLocation(ctx context.Context, token, rid, postID, id string) (out contentquery.CommentLocation[PublicComment], err error) {
	defer s.completed("comment_location", rid, time.Now(), &err)
	if !s.config.Enabled {
		return out, ErrModuleUnavailable
	}
	if !ValidID(postID) || !ValidID(id) {
		return out, command.ErrInvalid
	}
	catalog, err := s.resources(ctx)
	if err != nil {
		return out, err
	}
	err = s.transaction(ctx, func(db *gorm.DB, now time.Time) error {
		viewer, err := reader(ctx, db, token, now, false)
		if err != nil {
			return err
		}
		if _, err = s.publicPostBase(ctx, db, now, postID, viewer, catalog); err != nil {
			return err
		}
		parent, err := loadPost(ctx, db, postID)
		if err != nil {
			return err
		}
		a, err := loadComment(ctx, db, id)
		if err != nil {
			return err
		}
		row := a.comment
		if row.AuthorID != viewer.ID || row.PostID == nil || *row.PostID != postID {
			return command.ErrNotFound
		}
		out.State = "closed"
		if !contentquery.MatchesCommentVersion(ctx, row.ContentVersion) {
			return nil
		}
		status, err := s.commentState(ctx, db, now, a)
		if err != nil {
			return err
		}
		if status == "scanning" || status == "review_pending" {
			out.State = "pending"
			return nil
		}
		if status != "published" || row.PublishedAt == nil {
			return nil
		}
		current, err := s.publicComment(ctx, db, now, id, parent, viewer, catalog)
		if errors.Is(err, command.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		root := current
		rootRow := row
		if row.RootCommentID != nil {
			rootAggregate, e := loadComment(ctx, db, *row.RootCommentID)
			if e != nil {
				return e
			}
			rootRow = rootAggregate.comment
			root, err = s.publicComment(ctx, db, now, rootRow.ID, parent, viewer, catalog)
			if errors.Is(err, command.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
		}
		if command.CommentExperience(ctx) {
			out.ParentContentVersion = row.ParentContentVersion
		}
		out.State, out.Section, out.Root, out.RootID, out.TargetID = "visible", "comments", &root, root.ID, id
		rootScope := s.scope("comments/public/"+postID+"/", viewer.ID)
		rootScope = contentquery.CommentScope(rootScope, row.ParentContentVersion, command.CommentExperience(ctx))
		rootQuery := db.Model(&entity.WhisperComment{}).Where("post_id=? AND parent_content_version=? AND root_comment_id IS NULL AND published_at IS NOT NULL", postID, row.ParentContentVersion)
		if out.BeforeCursor, out.AfterCursor, err = s.commentLocationBounds(rootQuery, rootScope, rootRow, rootRow); err != nil {
			return err
		}
		if row.RootCommentID == nil {
			return nil
		}
		repliesQuery := db.Model(&entity.WhisperComment{}).Where("post_id=? AND parent_content_version=? AND root_comment_id=? AND published_at IS NOT NULL", postID, row.ParentContentVersion, root.ID)
		replies, err := whisperReplyWindow(repliesQuery, row)
		if err != nil {
			return err
		}
		repliesScope := s.scope("comments/public/"+postID+"/"+root.ID, viewer.ID)
		repliesScope = contentquery.CommentScope(repliesScope, row.ParentContentVersion, command.CommentExperience(ctx))
		out.RepliesBeforeCursor, out.RepliesAfterCursor, err = s.commentLocationBounds(repliesQuery, repliesScope, replies[0], replies[len(replies)-1])
		if err != nil {
			return err
		}
		ctx = contentquery.WithCommentAuthors(ctx, db, replies, func(row entity.WhisperComment) string { return row.AuthorID })
		for _, candidate := range replies {
			if candidate.ID == id {
				out.Replies = append(out.Replies, current)
				continue
			}
			item, e := s.publicComment(ctx, db, now, candidate.ID, parent, viewer, catalog)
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

func (s *Service) commentLocationBounds(q *gorm.DB, scope string, first, last entity.WhisperComment) (before, after string, err error) {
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

func whisperReplyWindow(q *gorm.DB, anchor entity.WhisperComment) ([]entity.WhisperComment, error) {
	var before, after []entity.WhisperComment
	err := q.Session(&gorm.Session{}).Where("(published_at,id)<(?,?::uuid)", *anchor.PublishedAt, anchor.ID).Order("published_at DESC,id DESC").Limit(4).Find(&before).Error
	if err != nil {
		return nil, err
	}
	err = q.Session(&gorm.Session{}).Where("(published_at,id)>(?,?::uuid)", *anchor.PublishedAt, anchor.ID).Order("published_at ASC,id ASC").Limit(4).Find(&after).Error
	if err != nil {
		return nil, err
	}
	slices.Reverse(before)
	return slices.Concat(before, []entity.WhisperComment{anchor}, after), nil
}
