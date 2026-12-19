package app

import (
	"context"
	"strings"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/modules/guide"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
)

// historyProvider 在请求到达时读取已装配的服务。开发和业务入口均在注册路由后挂接暖评。
func (s *serviceSet) historyProvider(d ServiceDependencies, cfg ServiceConfig) func() map[string]resourceplaza.HistoryProjector {
	return func() map[string]resourceplaza.HistoryProjector { return s.historyReaders(d, cfg) }
}

// historyReaders 只组装当前已启用的来源，不跨连接读取也不写入额外的正文副本。
func (s *serviceSet) historyReaders(d ServiceDependencies, cfg ServiceConfig) map[string]resourceplaza.HistoryProjector {
	readers := map[string]resourceplaza.HistoryProjector{}
	if s.wishes != nil {
		readers["wish"] = func(ctx context.Context, db *gorm.DB, viewer resourceplaza.HistoryViewer, id string) (resourceplaza.HistoryItem, error) {
			v, e := s.wishes.HistoryComment(ctx, db, viewer.Now, viewer.ID, id)
			if e != nil {
				return resourceplaza.HistoryItem{}, e
			}
			target := resourceplaza.HistoryTarget{ID: v.WishID, Title: "心愿", RootID: v.RootCommentID, ReplyToID: v.ReplyToCommentID, ContentVersion: v.ContentVersion}
			r := ownerHistory(v.Status, v.Version, v.Body, v.PublicVisible, v.AllowedActions, target)
			if v.Kind == "author_supplement" {
				r.Kind = "supplement"
			}
			if r.Status == "rejected" && v.ReviewResult != nil && v.ReviewResult.Reason != nil {
				r.Reason = *v.ReviewResult.Reason
			}
			return r, nil
		}
	}
	if d.PublicContent != nil && d.PublicContent.whispers != nil && d.PublicContent.whispers.CommentsEnabled() {
		readers["whisper"] = func(ctx context.Context, db *gorm.DB, viewer resourceplaza.HistoryViewer, id string) (resourceplaza.HistoryItem, error) {
			v, e := d.PublicContent.whispers.HistoryComment(ctx, db, viewer.Now, viewer.ID, id)
			if e != nil {
				return resourceplaza.HistoryItem{}, e
			}
			target := resourceplaza.HistoryTarget{Title: "悄悄话", RootID: v.RootCommentID, ReplyToID: v.ReplyToCommentID, ContentVersion: v.ContentVersion}
			if v.PostID != nil {
				target.ID = *v.PostID
			}
			r := ownerHistory(v.Status, v.Version, v.Body, v.PublicVisible, v.AllowedActions, target)
			if r.Status == "rejected" && v.ReviewResult != nil && v.ReviewResult.Reason != nil {
				r.Reason = *v.ReviewResult.Reason
			}
			return r, nil
		}
	}
	if cfg.GuideSubmissionsPaused != nil {
		readers["guide"] = guideHistory
	}
	return readers
}

func ownerHistory(status string, version int64, body *string, visible *bool, actions []string, target resourceplaza.HistoryTarget) resourceplaza.HistoryItem {
	r := resourceplaza.HistoryItem{Status: status, Version: version}
	if target.RootID != nil {
		r.Kind = "reply"
	}
	switch status {
	case "scanning", "review_pending", "pending", "pending_scan", "pending_review":
		r.Status = "pending"
	case "published":
		if visible == nil || !*visible {
			r.Status = "unavailable"
		} else {
			r.AllowedActions = append(r.AllowedActions, "locate")
		}
	case "withdrawn", "rejected":
	default:
		r.Status = "unavailable"
	}
	if r.Status != "unavailable" && r.Status != "withdrawn" && body != nil {
		r.Body = *body
		r.Target = &target
	}
	for _, action := range actions {
		if strings.HasSuffix(action, "Withdraw") {
			r.AllowedActions = append(r.AllowedActions, "withdraw")
		}
		if strings.HasSuffix(action, "Update") && r.Target != nil {
			r.AllowedActions = append(r.AllowedActions, "edit")
		}
	}
	return r
}

func guideHistory(_ context.Context, db *gorm.DB, viewer resourceplaza.HistoryViewer, id string) (resourceplaza.HistoryItem, error) {
	v, title, visible, withdraw, e := guide.HistoryComment(db, viewer.ID, id, viewer.Muted)
	if e != nil {
		return resourceplaza.HistoryItem{}, e
	}
	r := resourceplaza.HistoryItem{Version: v.Version, Status: v.Status, Body: v.Body, Reason: v.Reason}
	if v.RootID != nil {
		r.Kind = "reply"
	}
	if visible {
		r.Status = "published"
		r.AllowedActions = []string{"locate"}
	}
	if title != "" || withdraw {
		r.Target = &resourceplaza.HistoryTarget{ID: v.GuideID, Title: title}
		if title == "" {
			r.Target.Title = "攻略"
		}
		if visible {
			r.Target.RootID, r.Target.ReplyToID = v.RootID, v.ReplyToCommentID
		}
	}
	if withdraw {
		r.AllowedActions = append(r.AllowedActions, "withdraw")
	}
	return r, nil
}
