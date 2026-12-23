package wish

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// ReadPublicationChain 为已授权的后台事务读取可用于公众号的已审投影。
// 完成的心愿只有在当前还愿故事公开时，才能连同原始已审心愿正文组成发布素材。
func (s *Service) ReadPublicationChain(ctx context.Context, db *gorm.DB, now time.Time, requestID, id string) (original PublicContent, story *PublicContent, err error) {
	a, err := readAggregate(ctx, db, id, false)
	if err != nil {
		return original, nil, err
	}
	if a.row.State == string(Fulfilled) {
		p, e := s.publicStory(ctx, db, id)
		if e != nil {
			return original, nil, e
		}
		if a.row.PublishedAt == nil || !reviewReady(a.snapshot) {
			return original, nil, command.ErrNotFound
		}
		topics, e := contentquery.ResponseTopics(ctx, a.content.PublicTopics, a.content.PublicTitleTopics)
		if e != nil {
			return original, nil, e
		}
		original.Topics, original.TitleTopics = topics.Topics, topics.TitleTopics
		original.Title = publicTitle(a.content)
		original.Body = a.snapshot.Review.PublicBody
		original.ID = a.row.ID
		original.Images = a.images
		original.Author = s.publicAuthor(ctx, a, a.snapshot.Review.Tags)
		original.IdentityMode = a.row.IdentityMode
		original.SchoolRelated = *a.snapshot.Review.SchoolRelated
		original.NoticeCodes = []string{}
		return original, &p, nil
	}
	original, err = s.approvedPublicContent(ctx, requestID, now, a)
	if err != nil && !errors.Is(err, command.ErrNotFound) && !errors.Is(err, command.ErrInternal) {
		err = command.ErrNotFound
	}
	return original, nil, err
}

// ReadAdminMetadata 供已授权的后台事务读取非正文统计与期限，不赋予内容或图片读取权限。
func (s *Service) ReadAdminMetadata(ctx context.Context, db *gorm.DB, now time.Time, id string) (PublicContent, error) {
	var row entity.Wish
	if err := db.WithContext(ctx).Where("id=? AND draft_deleted_at IS NULL", id).Take(&row).Error; err != nil {
		return PublicContent{}, err
	}
	items := []PublicContent{{ID: row.ID, FirstPublishedAt: row.FirstPublishedAt, PublishedAt: row.PublishedAt, ExpiresAt: row.ExpiresAt}}
	if row.TaskBoxEventID != nil {
		if !TaskBoxSupported(ctx) {
			return PublicContent{}, command.ErrNotFound
		}
		var event entity.TaskBoxEvent
		if err := db.WithContext(ctx).Where("id=?", *row.TaskBoxEventID).Take(&event).Error; err != nil {
			return PublicContent{}, err
		}
		items[0].TaskBoxFields = taskBoxFields(&event, now)
	}
	if err := s.enrichWishMetadata(ctx, db, items, "", now); err != nil {
		return PublicContent{}, err
	}
	var support Support
	if err := db.WithContext(ctx).Raw("SELECT public.admin_wish_support_count(?)", id).Scan(&support.SupportCount).Error; err != nil {
		return PublicContent{}, err
	}
	items[0].Support = &support
	return items[0], nil
}
