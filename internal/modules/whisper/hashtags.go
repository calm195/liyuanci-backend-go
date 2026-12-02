package whisper

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// ReadHashtagPost 复用当前公开投影并遵守模块开关，不读取私有身份或记录详情浏览。
func (s *Service) ReadHashtagPost(ctx context.Context, db *gorm.DB, now time.Time, id string) (title, body, label string, version int64, err error) {
	if !s.config.Enabled {
		return "", "", "", 0, command.ErrNotFound
	}
	row, err := s.ReadPublicationPost(ctx, db, now, id)
	if contentquery.TopicsEnabled(ctx) {
		row.Title = contentquery.TopicDisplay(row.Title, row.Topics)
		row.Body = contentquery.TopicDisplay(row.Body, row.Topics)
	}
	if row.NoticeText != nil {
		row.Body = *row.NoticeText + " · " + row.Body
	}
	return row.Title, row.Body, row.Identity.Label, row.ContentVersion, err
}
