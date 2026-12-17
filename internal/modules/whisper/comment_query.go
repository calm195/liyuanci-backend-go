package whisper

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/publishingpolicy"
)

func (s *Service) commentState(ctx context.Context, db *gorm.DB, now time.Time, a commentAggregate) (string, error) {
	if a.privacy || a.comment.PostID == nil {
		return "privacy_hold", nil
	}
	if a.isolated {
		return "isolated", nil
	}
	if a.restricted {
		return "restricted", nil
	}
	if a.comment.Lifecycle == "withdrawn" {
		return "withdrawn", nil
	}
	parent, e := loadPost(ctx, db, *a.comment.PostID)
	if e != nil {
		return "context_changed", missingRow(e)
	}
	if parent.privacy || parent.owner.Lifecycle != "active" {
		return "privacy_hold", nil
	}
	if parent.post.CurrentContentVersion != a.comment.ParentContentVersion {
		return "context_changed", nil
	}
	if a.comment.ReviewState != "approved" && (!parent.post.CommentsOpen || parent.post.CommentsEpoch != a.comment.CommentsEpoch) {
		return "context_changed", nil
	}
	if postState(parent) != "published" {
		return "context_changed", nil
	}
	if a.version.ReviewTaskID != nil {
		var task entity.ModerationTask
		if e := reviewTask(ctx, db, *a.version.ReviewTaskID, a.version.ContentRegistryID, a.comment.ContentVersion, &task); e != nil {
			return "", e
		}
		if task.Status == "cancelled" || task.Status == "obsolete" {
			return "cancelled", nil
		}
	}
	if a.comment.ReviewState == "approved" {
		return "published", nil
	}
	if a.comment.ReviewState == "pending" {
		return "review_pending", nil
	}
	return a.comment.ReviewState, nil
}

func (s *Service) ownerComment(ctx context.Context, db *gorm.DB, now time.Time, id, owner string) (out OwnerComment, err error) {
	a, e := loadComment(ctx, db, id)
	if e != nil {
		return out, e
	}
	if a.comment.AuthorID != owner {
		return out, command.ErrNotFound
	}
	state, e := s.commentState(ctx, db, now, a)
	if e != nil {
		return out, e
	}
	c := a.comment
	out = OwnerComment{
		RootCommentID: a.comment.RootCommentID, ReplyToCommentID: a.comment.ReplyToCommentID,
		ID:                   c.ID,
		Version:              c.Version,
		ContentVersion:       c.ContentVersion,
		Status:               state,
		CreatedAt:            timestamp(c.CreatedAt),
		UpdatedAt:            timestamp(c.UpdatedAt),
		AllowedActions:       []string{"whisperCommentWithdraw"},
		PostID:               c.PostID,
		ParentContentVersion: c.ParentContentVersion,
	}
	if c.Lifecycle == "withdrawn" {
		out.AllowedActions = []string{}
	}
	if c.PublishedAt != nil {
		v := timestamp(*c.PublishedAt)
		out.PublishedAt = &v
	}
	if !slices.Contains([]string{"privacy_hold", "isolated", "restricted"}, state) {
		var body string
		var identity CommentIdentitySnapshot
		if e = s.decrypt(ctx, "whisper_comment_body", id, c.ContentVersion, a.version.BodyCipher, &body); e != nil {
			return OwnerComment{}, e
		}
		if e = s.decrypt(ctx, "whisper_comment_identity", id, c.ContentVersion, a.version.IdentityCipher, &identity); e != nil {
			return OwnerComment{}, e
		}
		out.Body, out.IdentityInput = &body, &identity.IdentityInput
		if command.CommentExperience(ctx) && identity.Mode == "semi" {
			changed := strings.TrimSpace(a.author.Nickname) != identity.ProfileNickname
			out.ProfileNicknameChanged = &changed
			out.ComparedProfileVersion = a.author.Version
		}
	}
	if state != "privacy_hold" && a.version.ReviewTaskID != nil {
		var task entity.ModerationTask
		if e = reviewTask(ctx, db, *a.version.ReviewTaskID, a.version.ContentRegistryID, c.ContentVersion, &task); e != nil {
			return OwnerComment{}, e
		}
		decision := "pending"
		if slices.Contains([]string{"approved", "rejected", "cancelled"}, task.Status) {
			decision = task.Status
		}
		out.ReviewResult = &ReviewResult{Decision: decision, ContentVersion: c.ContentVersion}
		if decision == "rejected" {
			out.ReviewResult.Reason, out.ReviewResult.RevisionSuggestion = task.Reason, task.RevisionSuggestion
		}
	}
	limited, e := restrictedAccount(ctx, db, owner, now)
	if e != nil {
		return OwnerComment{}, e
	}
	if !limited && !slices.Contains([]string{"privacy_hold", "isolated", "restricted"}, state) && c.PostID != nil {
		var parent entity.WhisperPost
		if e = db.WithContext(ctx).Where("id=?", *c.PostID).Take(&parent).Error; e != nil {
			return OwnerComment{}, e
		}
		if _, e = s.commentContext(ctx, db, now, *c.PostID, owner, parent.CommentsEpoch); e == nil {
			allowed, failure := publishingpolicy.Allowed(ctx, db, publishingpolicy.Comment, a.author.Verification)
			if failure != nil {
				return OwnerComment{}, failure
			}
			if allowed && c.RootCommentID != nil {
				allowed, e = ReplyContextEligible(ctx, db, c, now)
				if e != nil {
					return OwnerComment{}, e
				}
			}
			if allowed && parent.CurrentContentVersion == c.ParentContentVersion && c.Lifecycle == "active" && (!a.version.CommentExperience || command.CommentExperience(ctx)) {
				out.AllowedActions = append(out.AllowedActions, "whisperCommentUpdate")
			}
		} else if !errors.Is(e, command.ErrNotFound) && !errors.Is(e, command.ErrBlockedInteraction) {
			return OwnerComment{}, e
		}
	}
	// 隐私状态优先抹除旧父帖关联；候选只在完成脱敏并解除父外键后读取。
	if state == "privacy_hold" {
		out.PostID = nil
		if c.PostID == nil && c.Lifecycle == "active" && len(c.RecoveryCipher) > 0 {
			var body string
			if e = s.decrypt(ctx, "whisper_comment_recovery", id, c.ContentVersion, c.RecoveryCipher, &body); e != nil {
				return OwnerComment{}, e
			}
			out.RecoveryBody = &body
		}
	}
	if command.CommentExperience(ctx) {
		visible := false
		out.PublicVisible = &visible
		if out.PostID != nil && out.Body != nil {
			parentOK, e := s.postPublicNow(ctx, db, now, *out.PostID)
			if e != nil {
				return OwnerComment{}, e
			}
			if parentOK {
				parent, e := loadPost(ctx, db, *out.PostID)
				if e != nil {
					return OwnerComment{}, e
				}
				var n int64
				if e = visibleCommentsQuery(ctx, db, *out.PostID, parent.post.CurrentContentVersion, now).Where("c.id=?", id).Count(&n).Error; e != nil {
					return OwnerComment{}, e
				}
				visible = n == 1
				if c.ReplyToCommentID != nil && c.ParentContentVersion == parent.post.CurrentContentVersion {
					catalog, e := s.resourcesWithDB(ctx, db)
					if e != nil {
						return OwnerComment{}, e
					}
					target, e := s.publicComment(ctx, db, now, *c.ReplyToCommentID, parent, audience{}, catalog)
					if e != nil && !errors.Is(e, command.ErrNotFound) {
						return OwnerComment{}, e
					}
					if e == nil && !target.Tombstone {
						out.ReplyToLabel = target.Identity.Label
					}
				}
			}
		}
	}
	return out, nil
}

func (s *Service) publicComment(ctx context.Context, db *gorm.DB, now time.Time, id string, parent aggregate, viewer audience, c CatalogSnapshot) (out PublicComment, err error) {
	var n int64
	if e := visibleCommentsQuery(ctx, db, parent.post.ID, parent.post.CurrentContentVersion, now).Where("c.id=?", id).Count(&n).Error; e != nil {
		return out, e
	}
	if n != 1 {
		root, e := loadComment(ctx, db, id)
		if e != nil {
			return out, e
		}
		if root.comment.Lifecycle == "withdrawn" && root.comment.RootCommentID == nil && root.comment.PublishedAt != nil && root.comment.ParentContentVersion == parent.post.CurrentContentVersion && !root.privacy && !root.isolated && !root.restricted && root.author.Lifecycle == "active" {
			if e = visibleCommentsQuery(ctx, db, parent.post.ID, parent.post.CurrentContentVersion, now).Where("c.root_comment_id=?", id).Count(&n).Error; e != nil {
				return out, e
			}
			if n > 0 {
				return PublicComment{Tombstone: command.CommentExperience(ctx), ID: id, Version: root.comment.Version, ContentVersion: root.comment.ContentVersion, Body: "该评论已删除", Identity: PublicIdentity{Mode: "anonymous", Label: "已删除"}, PublishedAt: timestamp(*root.comment.PublishedAt), PostID: parent.post.ID, ParentContentVersion: parent.post.CurrentContentVersion, ReplyCount: n, NoticeCodes: []string{}, AllowedActions: []string{}}, nil
			}
		}
		return out, command.ErrNotFound
	}
	a, e := loadComment(ctx, db, id)
	if e != nil {
		return out, e
	}
	identity, e := s.publicCommentIdentity(ctx, db, a, parent, c)
	if e != nil {
		return out, e
	}

	out = PublicComment{
		AvatarURL:        contentquery.CommentAvatar(ctx, db, a.author.ID, a.version.CommentExperience),
		AuthorUnverified: contentquery.ShowUnverifiedAuthor(ctx, a.author.Verification == "verified"),
		RootCommentID:    a.comment.RootCommentID, ReplyToCommentID: a.comment.ReplyToCommentID,
		ID:                   id,
		Version:              a.comment.Version,
		ContentVersion:       a.comment.ContentVersion,
		Body:                 *a.version.PublicBody,
		Identity:             identity,
		PublishedAt:          timestamp(*a.comment.PublishedAt),
		SchoolRelated:        *a.version.SchoolRelated,
		NoticeCodes:          []string{},
		ViewerIsAuthor:       viewer.ID == a.comment.AuthorID,
		AllowedActions:       []string{},
		PostID:               parent.post.ID,
		ParentContentVersion: a.comment.ParentContentVersion,
	}
	if command.CommentExperience(ctx) {
		out.PublishedAt = a.comment.PublishedAt.UTC().Format(time.RFC3339Nano)
	}
	if a.comment.RootCommentID == nil {
		if e = visibleCommentsQuery(ctx, db, parent.post.ID, parent.post.CurrentContentVersion, now).Where("c.root_comment_id=?", id).Count(&out.ReplyCount).Error; e != nil {
			return PublicComment{}, e
		}
	}
	if a.comment.ReplyToCommentID != nil {
		targetID := *a.comment.ReplyToCommentID
		var visible int64
		if e = visibleCommentsQuery(ctx, db, parent.post.ID, parent.post.CurrentContentVersion, now).Where("c.id=?", targetID).Count(&visible).Error; e != nil {
			return PublicComment{}, e
		}
		if visible == 1 {
			target, e := loadComment(ctx, db, targetID)
			if e != nil {
				return PublicComment{}, e
			}
			name, e := s.publicCommentIdentity(ctx, db, target, parent, c)
			if e != nil && !errors.Is(e, command.ErrNotFound) {
				return PublicComment{}, e
			}
			if e == nil {
				out.ReplyToLabel = name.Label
			}
		}
	}

	out.NoticeCodes, out.NoticeText, e = publicSchoolNotice(ctx, db, out.SchoolRelated, "whisper_comment", id,
		a.version.ContentRegistryID, a.version.ContentVersion, a.version.ReviewTaskID)
	if e != nil {
		return PublicComment{}, e
	}
	out.SchoolRelated = contentquery.PublicSchoolRelated(ctx, out.SchoolRelated, out.NoticeText != nil)
	if viewer.ID != "" && !viewer.Restricted && !out.ViewerIsAuthor {
		out.AllowedActions = append(out.AllowedActions, "whisperReportCreate")
	}
	return out, nil
}

func (s *Service) publicCommentIdentity(ctx context.Context, db *gorm.DB, a commentAggregate, parent aggregate, c CatalogSnapshot) (PublicIdentity, error) {
	id := a.comment.ID
	var identity PublicIdentity
	var e error
	if json.Unmarshal(a.version.PublicIdentity, &identity) != nil || identity.Mode != a.version.IdentityMode ||
		!slices.Contains([]string{"anonymous", "semi", "named"}, identity.Mode) {
		return PublicIdentity{}, command.ErrNotFound
	}
	if isPublicationRead(ctx) {
		if e = publicationAlias(ctx, db, "comment", id); e != nil {
			return PublicIdentity{}, e
		}
	} else {
		var alias entity.WhisperAlias
		if e = db.WithContext(ctx).Where("post_id=? AND actor_id=?", parent.post.ID, a.comment.AuthorID).Take(&alias).Error; e != nil {
			return PublicIdentity{}, e
		}
	}
	approvedNickname := identity.Label
	identity.IsAuthor = a.comment.AuthorID == parent.post.OwnerID
	identity, e = projectIdentity(identity, a.author.HideIdentityTags, c.Grades)
	if e != nil {
		return PublicIdentity{}, e
	}
	// 只展示随当前评论版本审核通过的署名；旧版本继续展示经复核的标签。
	if identity.Mode == "semi" && validText(approvedNickname, 1, 40) {
		identity.Label = approvedNickname
	}
	return s.fixedIdentity(ctx, identity, a.version.IdentityMode, a.author)
}

// GetComment 仅提供本人当前投影，不提供独立公开原稿详情入口。
func (s *Service) GetComment(ctx context.Context, token, rid, id string) (out OwnerComment, err error) {
	defer s.completed("comment_get", rid, time.Now(), &err)
	if !s.config.Enabled {
		return out, ErrModuleUnavailable
	}
	if !ValidID(id) {
		return out, command.ErrInvalid
	}
	err = s.transaction(ctx, func(db *gorm.DB, now time.Time) error {
		a, e := reader(ctx, db, token, now, false)
		if e != nil {
			return e
		}
		out, e = s.ownerComment(ctx, db, now, id, a.ID)
		return e
	})
	if err != nil {
		out = OwnerComment{}
	}
	return
}

// ListComments 公开列表按发布时间正序，本人列表按创建时间倒序；候选游标独立于可见项。
func (s *Service) ListComments(ctx context.Context, token, rid, postID string, own bool, q Query) (out any, err error) {
	return s.listCommentPage(ctx, token, rid, postID, own, q, nil)
}

// CommentThread 从一次可重复读事务返回可见根楼和第一批回复。
func (s *Service) CommentThread(ctx context.Context, token, rid, postID, rootID string) (out contentquery.CommentThread[PublicComment], err error) {
	if rootID == "" {
		return out, command.ErrInvalid
	}
	result, err := s.listCommentPage(ctx, token, rid, postID, false, Query{RootCommentID: rootID, Limit: 20}, &out.Root)
	if err != nil {
		return out, err
	}
	page := result.(Page[PublicComment])
	out.ParentContentVersion = page.ParentContentVersion
	out.Replies = page.Items
	if page.NextCursor != nil {
		out.RepliesAfterCursor = *page.NextCursor
	}
	return out, nil
}

func (s *Service) listCommentPage(ctx context.Context, token, rid, postID string, own bool, q Query, root *PublicComment) (out any, err error) {
	defer s.completed("comments_list", rid, time.Now(), &err)
	if !s.config.Enabled {
		return nil, ErrModuleUnavailable
	}
	if q.Limit == 0 {
		q.Limit = 20
	}
	if q.Limit < 1 || q.Limit > 50 || !own && !ValidID(postID) {
		return nil, command.ErrInvalid
	}
	c, e := s.resources(ctx)
	if e != nil {
		return nil, e
	}
	err = s.transaction(ctx, func(db *gorm.DB, now time.Time) error {
		viewer, e := reader(ctx, db, token, now, !own)
		if e != nil {
			return e
		}
		scope := s.scope("comments/public/"+postID+"/"+q.RootCommentID, viewer.ID)
		if own {
			scope = s.scope("comments/own", viewer.ID)
		}
		var parent aggregate
		query := db.WithContext(ctx).Model(&entity.WhisperComment{})
		column, order, compare := "published_at", "ASC", ">"
		if own {
			query = query.Where("author_id=?", viewer.ID)
			column, order, compare = "created_at", "DESC", "<"
		} else {
			if _, e = s.publicPostBase(ctx, db, now, postID, viewer, c); e != nil {
				return e
			}
			parent, e = loadPost(ctx, db, postID)
			if e != nil {
				return e
			}
			scope = contentquery.CommentScope(scope, parent.post.CurrentContentVersion, command.CommentExperience(ctx))

			if root != nil {
				item, err := s.publicComment(ctx, db, now, q.RootCommentID, parent, viewer, c)
				if err != nil {
					return err
				}
				if item.RootCommentID != nil || item.PostID != postID || item.ParentContentVersion != parent.post.CurrentContentVersion {
					return command.ErrNotFound
				}
				*root = item
			}
			query = query.Where("post_id=? AND parent_content_version=? AND published_at IS NOT NULL", postID, parent.post.CurrentContentVersion)
			if q.RootCommentID == "" {
				query = query.Where("root_comment_id IS NULL")
			} else {
				query = query.Where("root_comment_id=?", q.RootCommentID)
			}
		}
		after, e := s.decodeCursor(q.Cursor, scope)
		if e != nil {
			return e
		}
		if after.Backward {
			if own {
				return command.ErrInvalid
			}
			order, compare = "DESC", "<"
		}
		if after.ID != "" {
			query = query.Where("("+column+",id)"+compare+"(?,?)", after.At, after.ID)
		}
		var rows []entity.WhisperComment
		if e = query.Order(column + " " + order + ",id " + order).Limit(q.Limit + 1).Find(&rows).Error; e != nil {
			return e
		}
		var next *string
		if len(rows) > q.Limit {
			rows = rows[:q.Limit]
			last := rows[len(rows)-1]
			at := last.CreatedAt
			if !own {
				at = *last.PublishedAt
			}
			v := s.encodeCursor(cursor{Scope: scope, ID: last.ID, At: at, Backward: after.Backward})
			next = &v
		}
		if after.Backward {
			slices.Reverse(rows)
		}
		if own {
			page := Page[OwnerComment]{Items: []OwnerComment{}, NextCursor: next}
			for _, r := range rows {
				v, e := s.ownerComment(ctx, db, now, r.ID, viewer.ID)
				if e != nil {
					return e
				}
				page.Items = append(page.Items, v)
			}
			out = page
		} else {
			page := Page[PublicComment]{Items: []PublicComment{}, NextCursor: next}
			if command.CommentExperience(ctx) {
				page.ParentContentVersion = parent.post.CurrentContentVersion
			}
			ctx = contentquery.WithCommentAuthors(ctx, db, rows, func(row entity.WhisperComment) string { return row.AuthorID })
			for _, r := range rows {
				v, e := s.publicComment(ctx, db, now, r.ID, parent, viewer, c)
				if errors.Is(e, command.ErrNotFound) {
					continue
				}
				if e != nil {
					return e
				}
				page.Items = append(page.Items, v)
			}
			out = page
		}
		return nil
	})
	if err != nil {
		out = nil
	}
	return
}

// HistoryComment 在调用方的读快照内复用本人详情的权限、解密与可见性规则。
func (s *Service) HistoryComment(ctx context.Context, db *gorm.DB, now time.Time, owner, id string) (OwnerComment, error) {
	return s.ownerComment(ctx, db, now, id, owner)
}
