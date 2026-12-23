package wish

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/contentreview"
	"github.com/calm195/liyuanci-backend-go/internal/modules/publishingpolicy"
)

// Result 按当前权限选择互斥的本人或公开视图；从不回退到旧版本正文。
type Result struct {
	ReviewStage string `json:"review_stage,omitempty"`
	TaskBoxFields
	PublicVisible          *bool      `json:"public_visible,omitempty"`
	LimitedRevision        bool       `json:"limited_revision,omitempty"`
	Hidden                 bool       `json:"hidden,omitempty"`
	AuthorUnverified       bool       `json:"author_unverified,omitempty"`
	StoryTopics            []string   `json:"story_topics,omitzero"`
	InheritedTopics        []string   `json:"inherited_topics,omitzero"`
	IsOwner                bool       `json:"is_owner"`
	Images                 []Image    `json:"images"`
	FirstPublishedAt       *time.Time `json:"first_published_at"`
	PublishedAt            *time.Time `json:"published_at"`
	ApplicationCount       int64      `json:"application_count"`
	CommentCount           int64      `json:"comment_count"`
	SupplementCount        int64      `json:"supplement_count"`
	ViewCount              int64      `json:"view_count"`
	Favorited              bool       `json:"favorited"`
	CommentsOpen           bool       `json:"comments_open"`
	CommentsEpoch          int64      `json:"comments_epoch"`
	Support                *Support   `json:"support,omitempty"`
	UnreadApplicationCount int        `json:"unread_application_count,omitempty"`
	// PeerDeleted只提供通用提示，不返回原应愿人的账号或身份。
	PeerDeleted                          bool                  `json:"peer_deleted,omitempty"`
	StoryReviewResult                    *contentreview.Result `json:"story_review_result,omitempty"`
	ID                                   string                `json:"id"`
	Version                              int64                 `json:"version"`
	ContentVersion                       int64                 `json:"content_version"`
	State                                State                 `json:"current_state"`
	AllowedActions                       []string              `json:"allowed_actions"`
	ApplicationInProgress                bool                  `json:"application_in_progress,omitempty"`
	ApplicationRequiresOwnerVerification bool                  `json:"application_requires_owner_verification,omitempty"`
	ExpiresAt                            *time.Time            `json:"expires_at"`
	PrivacyReviewRequired                bool                  `json:"privacy_review_required,omitempty"`
	OwnContent                           *ContentInput         `json:"own_content,omitempty"`
	Public                               *PublicContent        `json:"public,omitempty"`
	Participant                          *PublicContent        `json:"participant,omitempty"`
	ReviewResult                         *contentreview.Result `json:"review_result,omitempty"`
}

// PublicAuthor 仅含公开账号标识、昵称和当前允许的已审标签。
type PublicAuthor struct {
	unverified       bool
	GradeLabel       string       `json:"grade_label,omitempty"`
	DisplayID        string       `json:"display_id"`
	AvatarURL        string       `json:"avatar_url"`
	ProfileAvailable bool         `json:"profile_available"`
	ID               string       `json:"id"`
	Nickname         string       `json:"nickname"`
	IdentityTags     IdentityTags `json:"identity_tags"`
}

// PublicContent 只组合当前已审投影和公开元数据，不包含作者私有身份或原始密文。
type PublicContent struct {
	TaskCount      *int      `json:"task_count,omitempty"`
	CompletedCount *int      `json:"completed_count,omitempty"`
	CardKinds      *[]string `json:"card_kinds,omitempty"`
	TaskBoxFields
	AuthorUnverified bool       `json:"author_unverified,omitempty"`
	Topics           []string   `json:"topics,omitzero"`
	TitleTopics      []string   `json:"title_topics,omitzero"`
	InheritedTopics  []string   `json:"inherited_topics,omitzero"`
	OwnerID          string     `json:"-"`
	IdentityMode     string     `json:"identity_mode"`
	IsOwner          bool       `json:"is_owner"`
	Images           []Image    `json:"images"`
	FirstPublishedAt *time.Time `json:"first_published_at"`
	PublishedAt      *time.Time `json:"published_at"`
	ApplicationCount int64      `json:"application_count"`
	CommentCount     int64      `json:"comment_count"`
	SupplementCount  int64      `json:"supplement_count"`
	ViewCount        int64      `json:"view_count"`
	Favorited        bool       `json:"favorited"`
	CommentsOpen     bool       `json:"comments_open"`
	CommentsEpoch    int64      `json:"comments_epoch"`
	*Support
	HeatScore      int64        `json:"-"`
	Title          string       `json:"title"`
	RewardText     string       `json:"reward_text,omitempty"`
	ID             string       `json:"id"`
	Body           string       `json:"body"`
	ContentVersion int64        `json:"content_version"`
	SchoolRelated  bool         `json:"school_related"`
	NoticeCodes    []string     `json:"notice_codes"`
	NoticeText     string       `json:"notice_text"`
	Author         PublicAuthor `json:"author"`
	Category       string       `json:"category"`
	Campus         string       `json:"campus"`
	RewardMethod   string       `json:"reward_method"`
	ExpiresAt      *time.Time   `json:"expires_at,omitempty"`
}

// Query 约束公开筛选或本人状态筛选；游标绑定路由、主体及筛选，不能跨视图复用。
type Query struct {
	TaskBoxCategory string
	TaskBoxEventID  string
	ViewerToken     string
	Sort            string
	Keyword         string
	Category        string
	Campus          string
	State           State
	Cursor          string
	Limit           int
}

// PublicPage 使用上架时间及随机ID的降序稳定游标。
type PublicPage struct {
	Items      []PublicContent `json:"items"`
	NextCursor *string         `json:"next_cursor"`
}

// OwnPage 使用本人随机ID降序游标，结果始终复核当前会话及隐私屏障。
type OwnPage struct {
	Items      []Result `json:"items"`
	NextCursor *string  `json:"next_cursor"`
}

type pageCursor struct {
	Category    string    `json:"category,omitempty"`
	Backward    bool      `json:"backward,omitempty"`
	Score       int64     `json:"score,omitempty"`
	Scope       string    `json:"scope"`
	ID          string    `json:"id"`
	PublishedAt time.Time `json:"published_at"`
}

func (s *Service) encodeCursor(c pageCursor) string {
	b, _ := json.Marshal(c)
	mac := hmac.New(sha256.New, s.receiptKey)
	mac.Write([]byte("wish.cursor\x00"))
	mac.Write(b)
	return base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Service) decodeCursor(value, scope string) (out pageCursor, err error) {
	if value == "" {
		return out, nil
	}
	if len(value) > 2048 {
		return out, command.ErrInvalid
	}
	parts := strings.Split(value, ".")
	if len(parts) != 2 {
		return out, command.ErrInvalid
	}
	b, e := base64.RawURLEncoding.DecodeString(parts[0])
	if e != nil {
		return out, command.ErrInvalid
	}
	sig, e := base64.RawURLEncoding.DecodeString(parts[1])
	if e != nil {
		return out, command.ErrInvalid
	}
	mac := hmac.New(sha256.New, s.receiptKey)
	mac.Write([]byte("wish.cursor\x00"))
	mac.Write(b)
	if !hmac.Equal(sig, mac.Sum(nil)) || json.Unmarshal(b, &out) != nil || out.Scope != scope || !(validWishID(out.ID) && out.Category == "" || out.ID == "" && boxText(out.Category, 40)) {
		return pageCursor{}, command.ErrInvalid
	}
	return out, nil
}

func queryScope(kind, owner string, q Query) string {
	fields := []any{kind, owner, q.Category, q.Campus, q.State}
	if q.TaskBoxEventID != "" {
		fields = append(fields, q.TaskBoxEventID)
	}
	if q.Sort == contentquery.SortHot || q.Keyword != "" {
		fields = append(fields, q.Sort == contentquery.SortHot, q.Keyword)
	}
	b, _ := json.Marshal(fields)
	return string(b)
}

func validateQuery(q Query, own bool) error {
	if q.TaskBoxCategory != "" && (own || q.Category != taskBoxCategory || q.TaskBoxEventID != "" || !boxText(strings.TrimSpace(q.TaskBoxCategory), 40)) {
		return command.ErrInvalid
	}
	if q.Limit < 1 || q.Limit > 100 || q.TaskBoxEventID != "" && (!validWishID(q.TaskBoxEventID) || own || q.Category != "" && q.Category != taskBoxCategory) {
		return command.ErrInvalid
	}
	if own {
		if q.Sort != "" || q.Keyword != "" || q.Category != "" || q.Campus != "" ||
			q.State != "" &&
				!slices.Contains([]State{Draft, PendingReview, Rejected, Ready, Published, Matching, Realized, Fulfilled, Withdrawn, Expired}, q.State) {
			return command.ErrInvalid
		}
	} else {
		if q.State != "" ||
			q.Category != "" && q.Category != taskBoxCategory && !slices.Contains([]string{"help", "team", "items", "dating", "skill_exchange", "other"}, q.Category) ||
			q.Campus != "" && !campus(q.Campus) {
			return command.ErrInvalid
		}
	}
	return nil
}

func (s *Service) readTransaction(ctx context.Context, run func(*gorm.DB, time.Time) error) error {
	ctx, cancel := context.WithTimeout(ctx, s.config.Command.Timeout)
	defer cancel()
	// 可重复读保证会话、当前版本、审核绑定和屏障来自同一数据库快照，不拼接不同时刻的权限。
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var now time.Time
		if e := db.Raw("SELECT clock_timestamp()").Scan(&now).Error; e != nil {
			return e
		}
		return run(db, now)
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
}

func currentReader(ctx context.Context, db *gorm.DB, token string, now time.Time) (string, error) {
	if token == "" {
		return "", command.ErrUnauthenticated
	}
	h := sha256.Sum256([]byte(token))
	var rows []struct{ ID string }
	e := db.WithContext(ctx).Model(&entity.Session{}).
		Table("public.sessions AS s").
		Select("a.id").
		Joins("JOIN public.accounts a ON a.id=s.account_id").
		Where(
			"s.subject_kind='student' AND s.token_hash=? AND s.auth_epoch=a.auth_epoch AND s.revoked_at IS NULL AND s.expires_at>? AND a.lifecycle='active'",
			h[:],
			now,
		).Find(&rows).Error
	if e != nil {
		return "", e
	}
	if len(rows) != 1 {
		return "", command.ErrUnauthenticated
	}
	return rows[0].ID, nil
}

func readError(err error) error {
	if err == nil {
		return nil
	}
	for _, known := range []error{
		command.ErrInvalid,
		command.ErrUnauthenticated,
		command.ErrClientUpgradeRequired,
		command.ErrPosterDisabled,
		command.ErrVersionConflict,
		command.ErrNotFound,
		command.ErrForbidden,
		command.ErrInternal,
	} {
		if errors.Is(err, known) {
			return known
		}
	}
	return command.ErrUnavailable
}

func (s *Service) queryDone(operation, rid string, start time.Time, err *error) {
	*err = readError(*err)
	s.policy.finish("心愿查询操作完成", operation, rid, start, *err)
}

func (s *Service) publicContent(ctx context.Context, rid string, now time.Time, a aggregate) (out PublicContent, err error) {
	if a.row.OperationalHidden {
		return out, command.ErrNotFound
	}
	return s.approvedPublicContent(ctx, rid, now, a)
}

// approvedPublicContent 供公共入口和已授权的运营素材读取复用已审投影。
func (s *Service) approvedPublicContent(ctx context.Context, rid string, now time.Time, a aggregate) (out PublicContent, err error) {
	if a.event != nil && !TaskBoxSupported(ctx) || a.row.IdentityMode == "semi" && !identitySupported(ctx) {
		return out, command.ErrNotFound
	}
	p, e := s.policy.Public(rid, now, a.owner, a.snapshot)
	if e != nil {
		return out, e
	}
	// 已审标签仍须属于批准枚举；年级由审核发布时校验，不在游客读取时调用外部字典。
	if p.IdentityTags.Grade != nil && strings.TrimSpace(*p.IdentityTags.Grade) == "" {
		return out, command.ErrNotFound
	}
	if p.IdentityTags.Campus != nil && !campus(*p.IdentityTags.Campus) ||
		p.IdentityTags.Gender != nil && !slices.Contains([]string{"male", "female", "undisclosed"}, *p.IdentityTags.Gender) {
		return out, command.ErrNotFound
	}
	topics, e := contentquery.ResponseTopics(ctx, a.content.PublicTopics, a.content.PublicTitleTopics)
	if e != nil {
		return out, e
	}
	return PublicContent{
		TaskBoxFields:    taskBoxFields(a.event, now),
		AuthorUnverified: contentquery.ShowUnverifiedAuthor(ctx, a.owner.Verified),
		Topics:           topics.Topics,
		TitleTopics:      topics.TitleTopics,
		ID:               a.row.ID,
		Body:             p.Body,
		ContentVersion:   a.row.CurrentContentVersion,
		SchoolRelated:    contentquery.PublicSchoolRelated(ctx, *a.snapshot.Review.SchoolRelated, false),
		NoticeCodes:      p.NoticeCodes,
		NoticeText:       p.NoticeText,
		Author:           s.publicAuthor(ctx, a, p.IdentityTags),
		OwnerID:          a.row.OwnerID, IdentityMode: a.row.IdentityMode, Images: a.images, FirstPublishedAt: a.row.FirstPublishedAt, PublishedAt: a.row.PublishedAt, CommentsOpen: a.row.CommentsOpen && (a.event == nil || !now.Before(a.event.OpensAt)), CommentsEpoch: a.row.CommentsEpoch,
		Category:     a.row.Category,
		Campus:       a.row.Campus,
		RewardMethod: a.content.RewardMethod,
		Title:        publicTitle(a.content),
		RewardText:   publicReward(a.content),
		ExpiresAt:    a.row.ExpiresAt,
	}, nil
}

func effectiveState(a aggregate, now time.Time) State {
	if a.snapshot.State == Published && a.row.ExpiresAt != nil && !now.Before(*a.row.ExpiresAt) {
		return Expired
	}
	return a.snapshot.State
}

// 不向愿主暴露危机、隐私复核或命中规则。
func ownReviewStage(ctx context.Context, db *gorm.DB, a aggregate, now time.Time) (string, error) {
	if a.task == nil || a.task.SubjectEpoch != a.account.AuthEpoch || a.task.HoldEpoch < a.snapshot.HoldEpoch ||
		a.row.OperationalHidden || a.snapshot.Restricted || a.snapshot.PrivacyHeld || a.task.PrivacyRecheck || a.task.CrisisRecheck {
		return "", nil
	}
	// 未到延迟阈值时，仅精确核对本轮检测是否已停止重试。
	var attention bool
	if a.task.Status == "pending" && now.Sub(a.task.CreatedAt) < contentreview.DelayThreshold {
		if p := pageFrom(ctx); p != nil {
			attention = p.attention[a.task.ID]
		} else if err := db.Raw("SELECT EXISTS(SELECT 1 FROM public.work_items WHERE status='attention' AND kind='wish_review' AND target_id=?)", a.task.ID).Scan(&attention).Error; err != nil {
			return "", err
		}
	}
	pending := slices.ContainsFunc(a.images, func(i Image) bool { return i.ScanState == "pending" })
	return contentreview.Progress(a.task.Status, a.task.CreatedAt, now, pending, attention), nil
}

func (s *Service) ownResult(ctx context.Context, db *gorm.DB, rid string, now time.Time, a aggregate) (out Result, err error) {
	limited, err := requiresLimitedRevision(ctx, db, a.row)
	if err != nil {
		return out, err
	}
	if a.row.RevisionContentVersion != nil {
		a, err = readAggregateVersion(ctx, db, a.row.ID, false, *a.row.RevisionContentVersion)
		if err != nil {
			return out, err
		}
	}
	if a.event != nil && !TaskBoxSupported(ctx) {
		return out, command.ErrClientUpgradeRequired
	}
	out = Result{
		TaskBoxFields:         taskBoxFields(a.event, now),
		LimitedRevision:       limited,
		Hidden:                a.row.OperationalHidden,
		PeerDeleted:           a.row.PeerDeleted,
		ID:                    a.row.ID,
		Version:               a.row.Version,
		ContentVersion:        a.content.ContentVersion,
		State:                 effectiveState(a, now),
		AllowedActions:        []string{},
		ExpiresAt:             a.row.ExpiresAt,
		PrivacyReviewRequired: a.snapshot.PrivacyHeld,
	}
	if command.CommentExperience(ctx) {
		_, failure := s.publicContent(ctx, rid, now, a)
		if failure != nil && !errors.Is(failure, command.ErrNotFound) {
			return Result{}, failure
		}
		visible := failure == nil && a.row.CurrentContentVersion == a.content.ContentVersion
		out.PublicVisible = &visible
	}
	if a.task != nil {
		out.ReviewStage, err = ownReviewStage(ctx, db, a, now)
		if err != nil {
			return Result{}, err
		}
		decision := "pending"
		if a.task.Status == "approved" || a.task.Status == "rejected" {
			decision = a.task.Status
		}
		out.ReviewResult = &contentreview.Result{Decision: decision, ContentVersion: a.content.ContentVersion}
		if decision == "rejected" {
			out.ReviewResult.Reason = a.task.Reason
			out.ReviewResult.RevisionSuggestion = a.task.RevisionSuggestion
		}
	}
	if a.row.CurrentStoryVersion > 0 {
		v, e := storyRow(ctx, db, a.row.ID, a.row.CurrentStoryVersion)
		if e != nil {
			return out, e
		}
		holds, e := ReadStoryHolds(ctx, db, a.row.ID)
		if e != nil {
			return out, e
		}
		out.PrivacyReviewRequired = out.PrivacyReviewRequired || holds.Active
		if v.ReviewTaskID != nil {
			t, e := pageTask(ctx, db, *v.ReviewTaskID)
			if e != nil {
				return out, e
			}
			decision := "pending"
			if t.Status == "approved" || t.Status == "rejected" {
				decision = t.Status
			}
			out.StoryReviewResult = &contentreview.Result{Decision: decision, ContentVersion: v.StoryVersion}
			if decision == "rejected" {
				out.StoryReviewResult.Reason = t.Reason
				out.StoryReviewResult.RevisionSuggestion = t.RevisionSuggestion
			}
		}
		var storyRestrictions int64
		if p := pageFrom(ctx); p != nil {
			if p.flags[a.row.ID].StoryRestricted {
				storyRestrictions = 1
			}
		} else if e = db.WithContext(ctx).Table("public.content_restrictions AS r").
			Joins("JOIN public.content_registry c ON c.id=r.content_id").
			Where("c.kind='story' AND c.entity_id=? AND r.active", a.row.ID).
			Count(&storyRestrictions).
			Error; e != nil {
			return out, e
		}
		if storyRestrictions == 0 && s.config.MaxStoryBytes > 0 && a.owner.Active && a.owner.Verified && !a.owner.Restricted &&
			!a.snapshot.Restricted {
			if contentquery.TopicsEnabled(ctx) && !out.PrivacyReviewRequired {
				topics, e := contentquery.DecodeVersionTopics(ctx, s.codec, "story", a.row.ID, a.row.CurrentStoryVersion, v.TopicsCipher)
				if e != nil {
					return out, e
				}
				out.StoryTopics = topics.Topics
			}
			out.AllowedActions = append(out.AllowedActions, "putWishesIdStory")
			if v.WithdrawnAt == nil {
				out.AllowedActions = append(out.AllowedActions, "postWishesIdStoryWithdraw")
			}
		}
	}
	if !out.PrivacyReviewRequired {
		c, e := s.readWishContent(ctx, a)
		if e != nil {
			return Result{}, e
		}
		out.IsOwner = true
		out.Images = a.images
		if a.row.OperationalHidden || a.row.RevisionContentVersion != nil {
			for i := range out.Images {
				out.Images[i].URL = "/api/v1/wish-images/" + out.Images[i].ID
			}
		}
		out.FirstPublishedAt = a.row.FirstPublishedAt
		out.PublishedAt = a.row.PublishedAt
		topics := contentquery.VersionTopics{}
		if contentquery.TopicsEnabled(ctx) {
			topics, e = contentquery.DecodeVersionTopics(ctx, s.codec, "wish", a.row.ID, a.content.ContentVersion, a.content.TopicsCipher)
			if e != nil {
				return Result{}, e
			}
			if a.row.State == "realized" || a.row.State == "fulfilled" {
				out.InheritedTopics, e = inheritedStoryTopics(ctx, a)
				if e != nil {
					return Result{}, e
				}
			}
		}
		out.OwnContent = &ContentInput{
			Topics:      topics.Topics,
			TitleTopics: topics.TitleTopics,
			ImageIDs:    c.ImageIDs, IdentityMode: a.row.IdentityMode,
			Category:                  c.Category,
			Title:                     contentTitle(c.Title),
			RewardText:                c.RewardText,
			Body:                      c.Body,
			Campus:                    c.Campus,
			IdentityTags:              &c.IdentityTags,
			IdentityDictionaryVersion: c.IdentityDictionaryVersion,
			RewardMethod:              &c.RewardMethod,
			DurationDays:              &c.DurationDays,
		}
		if a.event != nil {
			out.OwnContent.TaskBoxEventID = a.event.ID
			out.OwnContent.ExpectedTaskBoxEventVersion = a.event.Version
			out.OwnContent.DurationDays = nil
			out.OwnContent.RewardMethod = nil
		}
		out.AuthorUnverified = a.snapshot.State == Published && contentquery.ShowUnverifiedAuthor(ctx, a.owner.Verified)
	}
	if a.owner.Active && !a.owner.Restricted && !a.snapshot.Restricted {
		var allowed bool
		var failure error
		p := pageFrom(ctx)
		if p != nil && p.policy != nil {
			allowed = *p.policy
		} else {
			allowed, failure = publishingpolicy.Allowed(ctx, db, publishingpolicy.Wish, a.account.Verification)
			if p != nil && failure == nil {
				p.policy = &allowed
			}
		}
		if failure != nil {
			return Result{}, failure
		}
		for _, candidate := range []struct {
			action Action
			code   string
		}{
			{Edit, "putWishesIdContent"},
			{DeleteDraft, "deleteWishesIdDraft"},
			{SubmitReview, "postWishesIdSubmitReview"},
			{Publish, "postWishesIdPublish"},
			{Withdraw, "postWishesIdWithdraw"},
		} {
			if a.event != nil && command.TaskBoxWritesPaused(ctx, "owner") && candidate.action != Withdraw && candidate.action != DeleteDraft {
				continue
			}
			if !taskBoxActionAllowed(a, now, candidate.action) {
				continue
			}
			if limited && (candidate.action == Edit || candidate.action == SubmitReview) {
				if allowed && (candidate.action == Edit || a.row.RevisionContentVersion != nil &&
					(a.task == nil || a.task.Status == "rejected" || a.task.Status == "obsolete" || a.task.Status == "cancelled")) {
					out.AllowedActions = append(out.AllowedActions, candidate.code)
				}
				continue
			}
			_, e := s.policy.Plan(
				rid,
				now,
				lifecycleOwner(a.owner, candidate.action, allowed),
				a.snapshot,
				0,
				Change{
					Action:                 candidate.action,
					ExpectedVersion:        a.row.Version,
					ExpectedContentVersion: a.row.CurrentContentVersion,
					DurationDays:           int(a.row.DurationDays),
				},
			)
			if e == nil {
				out.AllowedActions = append(out.AllowedActions, candidate.code)
			}
		}
	}
	if ordinary(a.owner, a.snapshot) {
		if a.snapshot.State == Matching || a.snapshot.State == Realized {
			matches, e := currentMatches(ctx, db, a.row.ID)
			if e != nil {
				return Result{}, e
			}
			for _, m := range matches {
				ok, e := participantAllowed(ctx, db, m.HelperID, now)
				if e != nil {
					return Result{}, e
				}
				denied, e := blocked(ctx, db, m.RequesterID, m.HelperID)
				if e != nil {
					return Result{}, e
				}

				if ok && !denied && s.config.MaxStoryBytes > 0 {
					if a.snapshot.State == Matching {
						out.AllowedActions = append(out.AllowedActions, "postWishesIdComplete")
					}
					if a.snapshot.State == Realized && a.row.CurrentStoryVersion == 0 {
						out.AllowedActions = append(out.AllowedActions, "postWishesIdStories")
					}
				}
				if ok && !denied {
					out.AllowedActions = append(out.AllowedActions, "postWishesIdRollback")
				}
			}
		}
	}
	return out, nil
}

// Detail 对无token请求只给公开视图；显式坏token返回401，不降级游客绕过权限。
func (s *Service) Detail(ctx context.Context, token, rid, id string) (Result, error) {
	return s.detail(ctx, token, rid, id, false, false)
}

// OpenDetail 只为成功打开的公开心愿记录热度。
func (s *Service) OpenDetail(ctx context.Context, token, rid, id string) (Result, error) {
	return s.detail(ctx, token, rid, id, true, false)
}

// OwnDetail 从本人入口读取心愿和可执行动作。
func (s *Service) OwnDetail(ctx context.Context, token, rid, id string) (Result, error) {
	if token == "" {
		return Result{}, command.ErrUnauthenticated
	}
	return s.detail(ctx, token, rid, id, false, true)
}

func (s *Service) detail(ctx context.Context, token, rid, id string, trackView, own bool) (out Result, err error) {
	start := time.Now()
	defer func() {
		if recover() != nil {
			err = command.ErrInternal
		}
		s.queryDone("detail", rid, start, &err)
		if err != nil {
			out = Result{}
		}
	}()
	if !validWishID(id) {
		return out, command.ErrInvalid
	}
	publicView := false
	err = s.readTransaction(ctx, func(db *gorm.DB, now time.Time) (failure error) {
		actor := ""
		if token != "" {
			var e error
			actor, e = currentReader(ctx, db, token, now)
			if e != nil {
				return e
			}
		}
		defer func() {
			if failure == nil {
				failure = s.enrichResults(ctx, db, []*Result{&out}, actor, now)
			}
		}()
		a, e := readAggregate(ctx, db, id, false)
		if e != nil {
			return e
		}
		if own && actor != a.row.OwnerID || !own && a.row.OperationalHidden {
			return command.ErrNotFound
		}
		if a.event != nil && command.TaskBoxReadsPaused(ctx) {
			return command.ErrNotFound
		}
		if a.event != nil && !TaskBoxSupported(ctx) && actor != a.row.OwnerID {
			if _, err := s.publicContent(WithTaskBoxCapability(ctx, true), rid, now, a); err != nil {
				return err
			}
			return command.ErrClientUpgradeRequired
		}
		if actor != "" && actor != a.row.OwnerID && a.event != nil && TaskBoxReadV2(ctx) {
			denied, err := blocked(ctx, db, actor, a.row.OwnerID)
			if err != nil {
				return err
			}
			if denied {
				return command.ErrNotFound
			}
		}
		if actor == a.row.OwnerID {
			out, e = s.ownResult(ctx, db, rid, now, a)
			if e == nil {
				_, publicErr := s.publicContent(ctx, rid, now, a)
				publicView = publicErr == nil
				if publicView {
					state, readErr := readSupport(db, id, actor)
					if readErr != nil {
						return readErr
					}
					out.Support = &state
					out.ApplicationRequiresOwnerVerification = a.event == nil && !a.owner.Verified
					if e = appendWishCommentAction(ctx, db, &out, actor, a, now); e != nil {
						return e
					}
				}
			}
			return e
		}
		if actor != "" && (a.snapshot.State == Matching || a.snapshot.State == Realized || a.snapshot.State == Fulfilled) {
			var count int64
			if e = db.Model(&entity.Match{}).Where("wish_id=? AND helper_id=? AND status='current'", id, actor).Count(&count).Error; e != nil {
				return e
			}
			if count == 1 {
				if !a.owner.Active || a.snapshot.PrivacyHeld || a.snapshot.Restricted || !reviewReady(a.snapshot) {
					return command.ErrNotFound
				}
				topics, e := contentquery.ResponseTopics(ctx, a.content.PublicTopics, a.content.PublicTitleTopics)
				if e != nil {
					return e
				}
				p := PublicContent{
					AuthorUnverified: contentquery.ShowUnverifiedAuthor(ctx, a.owner.Verified),
					Topics:           topics.Topics,
					TitleTopics:      topics.TitleTopics,
					ID:               id,
					Body:             a.snapshot.Review.PublicBody,
					ContentVersion:   a.row.CurrentContentVersion,
					SchoolRelated:    contentquery.PublicSchoolRelated(ctx, *a.snapshot.Review.SchoolRelated, false),
					NoticeCodes:      []string{},
					Author:           s.publicAuthor(ctx, a, IdentityTags{}),
					OwnerID:          a.row.OwnerID, IdentityMode: a.row.IdentityMode, Images: a.images, FirstPublishedAt: a.row.FirstPublishedAt, PublishedAt: a.row.PublishedAt, CommentsOpen: a.row.CommentsOpen, CommentsEpoch: a.row.CommentsEpoch,
					Category:     a.row.Category,
					Campus:       a.row.Campus,
					RewardMethod: a.content.RewardMethod,
					Title:        publicTitle(a.content),
					RewardText:   publicReward(a.content),
					ExpiresAt:    a.row.ExpiresAt,
				}
				if !a.owner.HideIdentityTags {
					p.Author.IdentityTags = copyTags(a.snapshot.Review.Tags)
				}
				out = Result{
					PeerDeleted:    a.row.PeerDeleted,
					ID:             id,
					Version:        a.row.Version,
					ContentVersion: a.row.CurrentContentVersion,
					State:          a.snapshot.State,
					AllowedActions: []string{},
					ExpiresAt:      a.row.ExpiresAt,
					Participant:    &p,
				}
				return nil
			}
		}
		p, e := s.publicContent(ctx, rid, now, a)
		if e != nil {
			return command.ErrNotFound
		}
		publicView = true
		state, e := readSupport(db, id, actor)
		if e != nil {
			return e
		}
		out = Result{
			TaskBoxFields:  p.TaskBoxFields,
			Support:        &state,
			PeerDeleted:    a.row.PeerDeleted,
			ID:             id,
			Version:        a.row.Version,
			ContentVersion: a.row.CurrentContentVersion,
			State:          Published,
			AllowedActions: []string{},
			ExpiresAt:      a.row.ExpiresAt,
			Public:         &p,
		}
		out.ApplicationRequiresOwnerVerification = a.event == nil && !a.owner.Verified
		if actor != "" {
			if e = appendWishCommentAction(ctx, db, &out, actor, a, now); e != nil {
				return e
			}
			gate := applicationTarget(ctx, db, a, actor, now)
			if gate == nil {
				var row entity.Application
				e = db.Where(
					"wish_id=? AND applicant_id=? AND status IN ?",
					id,
					actor,
					[]string{"pending_scan", "pending_review", "active"},
				).Take(&row).Error
				switch {
				case errors.Is(e, gorm.ErrRecordNotFound):
					out.AllowedActions = append(out.AllowedActions, "postWishesIdApplications")
				case e != nil:
					return e
				default:
					// 只向申请人投影当前有效申请。失效记录仍由原去重和清理流程处理。
					out.ApplicationInProgress, e = ApplicationEligible(ctx, db, row, now)
					if e != nil {
						return e
					}
				}
			} else if !errors.Is(gate, command.ErrForbidden) && !errors.Is(gate, command.ErrConflict) && !errors.Is(gate, command.ErrBlockedInteraction) {
				return gate
			}
		}
		return nil
	})
	if err == nil && trackView && publicView {
		s.recordWishDetailView(ctx, rid, id, out.ContentVersion)
	}
	return out, err
}

// Own 列出当前本人状态，过期判断不等待补偿工作；隐私屏障生效时不解密旧正文。
func (s *Service) Own(ctx context.Context, token, rid string, q Query) (out OwnPage, err error) {
	start := time.Now()
	defer func() {
		if recover() != nil {
			err = command.ErrInternal
		}
		s.queryDone("own_list", rid, start, &err)
		if err != nil {
			out = OwnPage{}
		}
	}()
	if e := validateQuery(q, true); e != nil {
		return out, e
	}
	err = s.readTransaction(ctx, func(db *gorm.DB, now time.Time) error {
		owner, e := currentReader(ctx, db, token, now)
		if e != nil {
			return e
		}
		scope := queryScope("own", owner, q)
		if TaskBoxSupported(ctx) {
			scope += "/task-box"
		}
		cursor, e := s.decodeCursor(q.Cursor, scope)
		if e != nil {
			return e
		}
		rows := []entity.Wish{}
		query := db.Model(&entity.Wish{}).Where("owner_id=? AND draft_deleted_at IS NULL", owner)
		if !TaskBoxSupported(ctx) {
			query = query.Where("task_box_event_id IS NULL")
		}
		if q.State == Expired {
			query = query.Where("state='expired' OR (state='published' AND expires_at<=?)", now)
		} else if q.State == Published {
			query = query.Where("state='published' AND (task_box_event_id IS NOT NULL OR expires_at>?)", now)
		} else if q.State != "" {
			query = query.Where("state=?", q.State)
		}
		if cursor.ID != "" {
			query = query.Where("id<?", cursor.ID)
		}
		if e = query.Order("id DESC").Limit(q.Limit + 1).Find(&rows).Error; e != nil {
			return e
		}
		out.Items = []Result{}
		if len(rows) > q.Limit {
			next := s.encodeCursor(pageCursor{Scope: scope, ID: rows[q.Limit-1].ID})
			out.NextCursor = &next
			rows = rows[:q.Limit]
		}
		if len(rows) > 0 && contentquery.BatchEnabled(ctx) {
			ctx, e = loadPage(db.Statement.Context, db, nil, rows, owner, now, nil, false)
			if e != nil {
				return e
			}
		}
		for _, r := range rows {
			a, e := readAggregate(ctx, db, r.ID, false)
			if e != nil {
				return e
			}
			result, e := s.ownResult(ctx, db, rid, now, a)
			if e != nil {
				return e
			}
			if result.State == Published && !result.PrivacyReviewRequired && publicationEligible(a.owner, a.snapshot) {
				result.UnreadApplicationCount, e = unreadApplicationCount(ctx, db, r.ID, owner, now)
				if e != nil {
					return e
				}
			}
			out.Items = append(out.Items, result)
		}
		results := make([]*Result, 0, len(out.Items))
		for i := range out.Items {
			results = append(results, &out.Items[i])
		}
		return s.enrichResults(ctx, db, results, owner, now)
	})
	return out, err
}

// List 游客广场只输出当前已审且未过期内容；过滤和游标都在可重复读快照内计算。
func contentTitle(title string) string {
	if title == "" {
		return "未命名心愿"
	}
	return title
}
func publicTitle(c entity.WishVersion) string {
	if c.PublicTitle == nil {
		return "未命名心愿"
	}
	return contentTitle(*c.PublicTitle)
}
func publicReward(c entity.WishVersion) string {
	if c.PublicRewardText == nil {
		return ""
	}
	return *c.PublicRewardText
}
