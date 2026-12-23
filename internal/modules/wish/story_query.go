package wish

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// storyReadDone 在查询异常恢复后仍记录失败完成日志，避免把panic记为成功。
func (s *Service) storyReadDone(op, rid string, start time.Time, err *error) {
	if recover() != nil {
		*err = command.ErrInternal
	}
	s.queryDone(op, rid, start, err)
}

func (s *Service) publicStory(ctx context.Context, db *gorm.DB, id string) (out PublicContent, err error) {
	a, e := readAggregate(ctx, db, id, false)
	if e != nil {
		return out, e
	}
	if a.row.IdentityMode == "semi" && !identitySupported(ctx) {
		return out, command.ErrNotFound
	}
	if a.row.CurrentStoryVersion == 0 || a.row.State != "fulfilled" || a.snapshot.PrivacyHeld {
		return out, command.ErrNotFound
	}
	v, e := storyRow(ctx, db, id, a.row.CurrentStoryVersion)
	if e != nil {
		return out, e
	}
	if v.ReviewTaskID == nil || v.PublicBody == nil || !utf8.ValidString(*v.PublicBody) || strings.TrimSpace(*v.PublicBody) == "" ||
		v.ModerationStatus != "approved" ||
		v.SchoolRelated == nil ||
		v.SchoolDetectionState != "completed" ||
		v.SchoolDetectionVersion == "pending" {
		return out, command.ErrNotFound
	}
	t, e := pageTask(ctx, db, *v.ReviewTaskID)
	if e != nil {
		return out, e
	}
	if t.Status != "approved" || t.Decision == nil || *t.Decision != "approved" || *v.SchoolRelated && t.ReviewerID == nil {
		return out, command.ErrNotFound
	}
	ok, e := StoryEligible(ctx, db, a.row, v, t)
	if e != nil {
		return out, e
	}
	holds, e := ReadStoryHolds(ctx, db, id)
	if e != nil {
		return out, e
	}
	if !ok || holds.Active || holds.ParentActive {
		return out, command.ErrNotFound
	}
	var c entity.ContentRegistry
	if p := pageFrom(ctx); p != nil {
		c = p.registry[contentKey{"story", id, v.StoryVersion}]
		if c.ID == "" || c.ID != t.ContentID {
			return out, gorm.ErrRecordNotFound
		}
	} else if e = db.WithContext(ctx).Where(
		"id=? AND kind='story' AND entity_id=? AND content_version=?",
		t.ContentID,
		id,
		v.StoryVersion,
	).Take(&c).Error; e != nil {
		return out, e
	}
	if c.Status != "approved" || c.SchoolRelated == nil || *c.SchoolRelated != *v.SchoolRelated || c.SchoolDetectionState != "completed" ||
		c.SchoolDetectionVersion != v.SchoolDetectionVersion {
		return out, command.ErrNotFound
	}
	var tags IdentityTags
	if !a.account.HideIdentityTags {
		if json.Unmarshal(v.IdentityTags, &tags) != nil {
			return out, command.ErrUnavailable
		}
	}
	topics, e := contentquery.ResponseTopics(ctx, v.PublicTopics, v.PublicTitleTopics)
	if e != nil {
		return out, e
	}
	inherited, e := inheritedStoryTopics(ctx, a)
	if e != nil {
		return out, e
	}
	out = PublicContent{
		Topics:          topics.Topics,
		InheritedTopics: inherited,
		ID:              id,
		Body:            *v.PublicBody,
		ContentVersion:  v.StoryVersion,
		SchoolRelated:   contentquery.PublicSchoolRelated(ctx, *v.SchoolRelated, false),
		NoticeCodes:     []string{},
		Author:          s.publicAuthor(ctx, a, tags),
		OwnerID:         a.row.OwnerID, IdentityMode: a.row.IdentityMode, FirstPublishedAt: a.row.FirstPublishedAt, PublishedAt: v.PublishedAt,
		Category:     a.row.Category,
		Campus:       a.row.Campus,
		RewardMethod: a.content.RewardMethod,
		Title:        publicTitle(a.content), RewardText: publicReward(a.content),
	}
	return out, nil
}

// Story 只返回当前可公开的故事；作者身份也不能通过公开入口读取待审或被屏障内容。
func (s *Service) Story(ctx context.Context, token, rid, id string) (out PublicContent, err error) {
	defer func() {
		if err != nil {
			out = PublicContent{}
		}
	}()
	defer s.storyReadDone("story.detail", rid, time.Now(), &err)
	if !validWishID(id) {
		return out, command.ErrInvalid
	}
	var viewer string
	err = s.readTransaction(ctx, func(db *gorm.DB, now time.Time) error {
		if token != "" {
			var e error
			if viewer, e = currentReader(ctx, db, token, now); e != nil {
				return e
			}
		}
		var e error
		out, e = s.publicStory(ctx, db, id)
		out.IsOwner = viewer != "" && viewer == out.OwnerID
		return e
	})
	if err == nil && viewer != "" && viewer != out.OwnerID {
		s.recordStoryView(ctx, rid, id, viewer, out.ContentVersion)
	}
	return
}

// ShareInput 只指定当前公开内容目标，不能提交正文快照或客户端路由。
type ShareInput struct {
	TargetKind string `json:"target_kind"`
	ID         string `json:"id"`
}

// ShareLink 返回独立随机引用与小程序业务页路由。
type ShareLink struct {
	Ref          string `json:"ref"`
	MiniappRoute string `json:"miniapp_route"`
}

// ShareTarget 在打开分享时重新读取权威投影，不复用创建时内容。
type ShareTarget struct {
	TargetKind string        `json:"target_kind"`
	Target     PublicContent `json:"target"`
	GradeLabel string        `json:"grade_label,omitempty"`
}

func (s *Service) shareTarget(ctx context.Context, db *gorm.DB, kind, id, rid string, now time.Time) (out PublicContent, err error) {
	if kind == "story" {
		return s.publicStory(ctx, db, id)
	}
	a, e := readAggregate(ctx, db, id, false)
	if e != nil {
		return out, e
	}
	if a.event != nil && !TaskBoxSupported(ctx) {
		if _, err := s.publicContent(WithTaskBoxCapability(ctx, true), rid, now, a); err != nil {
			return out, err
		}
		return out, command.ErrClientUpgradeRequired
	}
	return s.publicContent(ctx, rid, now, a)
}

// CreateShare 要求当前普通会话及公开目标，重放仍重新授权，不新建重复引用。
func (s *Service) CreateShare(ctx context.Context, token, key, rid string, in ShareInput) (out ShareLink, err error) {
	defer func() {
		if err != nil {
			out = ShareLink{}
		}
	}()
	defer s.storyDone("share.create", rid, time.Now(), &err)
	if !validWishID(in.ID) || !validCommandKey(key) || (in.TargetKind != "wish" && in.TargetKind != "story") {
		return out, command.ErrInvalid
	}
	id := uuid.NewString()
	d := command.Definition{
		Kind:         "share.create",
		Method:       "POST",
		ResourcePath: "/api/v1/share-links",
		ActorKind:    "student",
		Access:       command.Ordinary,
		Discover: func(ctx context.Context, db *gorm.DB, _ command.Subject) (command.Discovery, error) {
			if in.TargetKind == "story" {
				return DiscoverStory(ctx, db, in.ID)
			}
			return discoverWish(ctx, db, in.ID)
		},
	}
	d.Authorize = func(ctx context.Context, tx *command.Tx) error {
		_, e := s.shareTarget(ctx, tx.DB(), in.TargetKind, in.ID, rid, tx.Now())
		return e
	}
	d.Apply = func(ctx context.Context, tx *command.Tx) (string, error) {
		return id, tx.DB().WithContext(ctx).Create(&entity.ShareLink{ID: id, TargetKind: in.TargetKind, TargetID: in.ID, CreatedAt: tx.Now()}).Error
	}
	d.Resolve = func(ctx context.Context, tx *command.Tx, ref string) error {
		var row entity.ShareLink
		if e := tx.DB().WithContext(ctx).Where("id=? AND target_kind=? AND target_id=?", ref, in.TargetKind, in.ID).Take(&row).Error; e != nil {
			return e
		}
		out = ShareLink{Ref: row.ID, MiniappRoute: "/" + sharePage(row.TargetKind) + "?ref=" + row.ID}
		return nil
	}
	_, err = s.engine.Execute(ctx, d, command.Input{Token: token, IdempotencyKey: key, RequestID: rid, Request: in})
	return
}

// ResolveShare 重新验证当前公开资格；下线、过期、撤回、注销或屏障后立即不可访问。
func (s *Service) ResolveShare(ctx context.Context, token, rid, ref string) (out ShareTarget, err error) {
	defer func() {
		if err != nil {
			out = ShareTarget{}
		}
	}()
	defer s.storyReadDone("share.resolve", rid, time.Now(), &err)
	if !validWishID(ref) {
		return out, command.ErrInvalid
	}
	err = s.readTransaction(ctx, func(db *gorm.DB, now time.Time) error {
		actor := ""
		if token != "" {
			var e error
			if actor, e = currentReader(ctx, db, token, now); e != nil {
				return e
			}
		}
		kind, target, e := s.publicShare(ctx, db, rid, ref, now)
		if e != nil {
			return e
		}
		if kind == "wish" {
			items := []PublicContent{target}
			if e = s.enrichWishMetadata(ctx, db, items, actor, now); e != nil {
				return e
			}
			target = items[0]
		} else {
			target.IsOwner = actor != "" && actor == target.OwnerID
		}
		out = ShareTarget{TargetKind: kind, Target: target}
		// 资料年级单独用于卡片，并沿用账户当前隐藏标签的选择。
		labels, ok := s.policy.grades.(interface {
			Label(context.Context, string) string
		})
		if !ok {
			return nil
		}
		// 半匿名分享只使用该内容明确选择并已审的标签，不能反查账号补齐隐藏资料。
		if target.IdentityMode == "semi" {
			if target.Author.IdentityTags.Grade != nil {
				out.GradeLabel = labels.Label(ctx, *target.Author.IdentityTags.Grade)
			}
			return nil
		}
		var author entity.Account
		if e = db.Select("hide_identity_tags", "identity_tags").Where("id=?", target.Author.ID).Take(&author).Error; e != nil {
			return e
		}
		if author.HideIdentityTags {
			return nil
		}
		var tags IdentityTags
		if e = json.Unmarshal(author.IdentityTags, &tags); e != nil {
			return e
		}
		if tags.Grade == nil {
			tags.Grade = target.Author.IdentityTags.Grade
		}
		if tags.Grade != nil {
			out.GradeLabel = labels.Label(ctx, *tags.Grade)
		}
		return nil
	})
	return
}

func (s *Service) publicShare(ctx context.Context, db *gorm.DB, rid, ref string, now time.Time) (string, PublicContent, error) {
	var row entity.ShareLink
	if err := db.Where("id=?", ref).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", PublicContent{}, command.ErrNotFound
		}
		return "", PublicContent{}, err
	}
	target, err := s.shareTarget(ctx, db, row.TargetKind, row.TargetID, rid, now)
	return row.TargetKind, target, err
}

// inheritedStoryTopics 只从本版本已获准公开的父心愿标题取话题，不使用作者私有正文。
func inheritedStoryTopics(ctx context.Context, a aggregate) ([]string, error) {
	if !contentquery.TopicsEnabled(ctx) {
		return nil, nil
	}
	// 显式空数组告诉新版阅读端无需根据展示标题再次猜测继承关系。
	if !reviewReady(a.snapshot) || a.content.PublicTitle == nil {
		return []string{}, nil
	}
	v, e := contentquery.DecodePublicTopics(a.content.PublicTopics, a.content.PublicTitleTopics)
	if e != nil {
		return nil, e
	}
	if v.Topics == nil {
		return contentquery.ParsedTopics(*a.content.PublicTitle), nil
	}
	if v.TitleTopics == nil {
		return []string{}, nil
	}
	return v.TitleTopics, nil
}
