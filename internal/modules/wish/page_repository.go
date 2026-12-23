package wish

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

type pageKey struct{}

type versionKey struct {
	id      string
	version int64
}

type contentKey struct {
	kind, id string
	version  int64
}

type pageFlags struct {
	ID                                     string
	Penalized, Restricted, StoryRestricted bool
	Blocked, SourceValid, HasApplications  bool
}

// wishPage 仅在一次只读事务的一个候选批次内使用，不能用于命令或跨请求复用。
type wishPage struct {
	actor      string
	people     map[string]participantFlags
	wishes     map[string]entity.Wish
	versions   map[versionKey]entity.WishVersion
	accounts   map[string]entity.Account
	events     map[string]entity.TaskBoxEvent
	registry   map[contentKey]entity.ContentRegistry
	tasks      map[string]entity.ModerationTask
	holds      map[string][]entity.PrivacyHold
	images     map[versionKey][]Image
	flags      map[string]pageFlags
	support    map[string]Support
	stories    map[string]entity.StoryVersion
	matches    map[string]entity.Match
	unread     map[string][]entity.Application
	applicants map[string]applicantFlags
	attention  map[string]bool
	policy     *bool
}

func pageFrom(ctx context.Context) *wishPage {
	p, _ := ctx.Value(pageKey{}).(*wishPage)
	return p
}

// 延迟到投影当前候选时才检查缺失引用，翻页边界之后的记录不影响本页。
func (p *wishPage) aggregate(id string, version int64) (aggregate, error) {
	w, ok := p.wishes[id]
	if !ok || w.DraftDeletedAt != nil {
		return aggregate{}, command.ErrNotFound
	}
	if version == 0 {
		version = w.CurrentContentVersion
	}
	k := versionKey{id, version}
	a := aggregate{
		row: w, account: p.accounts[w.OwnerID], content: p.versions[k],
		registry: p.registry[contentKey{"wish", id, version}],
		images:   append([]Image{}, p.images[k]...),
	}
	flags, ok := p.flags[id]
	if !ok || a.account.ID == "" || a.content.WishID == "" || a.registry.AuthorID != w.OwnerID {
		return a, gorm.ErrRecordNotFound
	}
	if w.TaskBoxEventID != nil {
		event, ok := p.events[*w.TaskBoxEventID]
		if !ok {
			return a, gorm.ErrRecordNotFound
		}
		a.event = &event
	}
	if a.content.ReviewTaskID != nil {
		t, ok := p.tasks[*a.content.ReviewTaskID]
		if !ok || t.ContentID != a.registry.ID || t.ContentVersion != version {
			return a, gorm.ErrRecordNotFound
		}
		a.task = &t
	}
	return assembleAggregate(a, flags.Penalized, flags.Restricted, p.holds[id])
}

func loadPage(ctx context.Context, db *gorm.DB, ids []string, own []entity.Wish, actor string, now time.Time, apps []entity.Application, public bool) (context.Context, error) {
	p, ids, err := loadPageSubjects(db, ids, own, actor, now)
	if err != nil {
		return nil, err
	}
	if public {
		if err = p.loadSupport(db, ids, actor); err != nil {
			return nil, err
		}
	} else if err = p.loadApplications(db, ids, actor, now, apps, own != nil); err != nil {
		return nil, err
	}
	return context.WithValue(ctx, pageKey{}, p), nil
}

func (p *wishPage) loadWishes(db *gorm.DB, ids []string, actor string, own bool, now time.Time) error {
	var versions, stories [][]any
	var accounts, events, tasks []string
	for _, w := range p.wishes {
		accounts = append(accounts, w.OwnerID)
		versions = append(versions, []any{w.ID, w.CurrentContentVersion})
		if own && w.RevisionContentVersion != nil {
			versions = append(versions, []any{w.ID, *w.RevisionContentVersion})
		}
		if w.CurrentStoryVersion > 0 {
			stories = append(stories, []any{w.ID, w.CurrentStoryVersion})
		}
		if w.TaskBoxEventID != nil {
			events = append(events, *w.TaskBoxEventID)
		}
	}
	var err error
	if p.accounts, err = contentquery.Index(db.Where("id IN ?", accounts), func(a entity.Account) string { return a.ID }); err != nil {
		return err
	}
	if len(events) > 0 {
		if p.events, err = contentquery.Index(db.Where("id IN ?", events), func(e entity.TaskBoxEvent) string { return e.ID }); err != nil {
			return err
		}
	}
	versionQuery := db
	if !own {
		versionQuery = db.Omit("body_cipher", "topics_cipher").Session(&gorm.Session{})
	}
	if p.versions, err = contentquery.Index(versionQuery.Where("(wish_id,content_version) IN ?", versions), func(v entity.WishVersion) versionKey { return versionKey{v.WishID, v.ContentVersion} }); err != nil {
		return err
	}
	for _, v := range p.versions {
		if v.ReviewTaskID != nil {
			tasks = append(tasks, *v.ReviewTaskID)
		}
	}
	if len(stories) > 0 {
		if p.stories, err = contentquery.Index(versionQuery.Where("(wish_id,story_version) IN ?", stories), func(v entity.StoryVersion) string { return v.WishID }); err != nil {
			return err
		}
		for _, v := range p.stories {
			if v.ReviewTaskID != nil {
				tasks = append(tasks, *v.ReviewTaskID)
			}
		}
	}
	// 草稿页可能没有任何审核任务。保留空索引，供后续合并应愿任务。
	if len(tasks) == 0 {
		p.tasks = make(map[string]entity.ModerationTask)
	} else if p.tasks, err = contentquery.Index(db.Where("id IN ?", tasks), func(t entity.ModerationTask) string { return t.ID }); err != nil {
		return err
	}
	q := db.Where("kind='wish' AND (entity_id,content_version) IN ?", versions)
	if len(stories) > 0 {
		q = q.Or("kind='story' AND (entity_id,content_version) IN ?", stories)
	}
	if p.registry, err = contentquery.Index(q, func(r entity.ContentRegistry) contentKey { return contentKey{r.Kind, r.EntityID, r.ContentVersion} }); err != nil {
		return err
	}
	var holds []entity.PrivacyHold
	if err = db.Where("target_kind IN ('wish','story') AND target_id IN ?", ids).Find(&holds).Error; err != nil {
		return err
	}
	p.holds = make(map[string][]entity.PrivacyHold)
	for _, h := range holds {
		p.holds[h.TargetID] = append(p.holds[h.TargetID], h)
	}
	if p.images, err = pageImages(db.Statement.Context, db, versions); err != nil {
		return err
	}
	return p.loadFlags(db, ids, actor, now)
}

// 历史限制按稳定主体判断，来源匹配只核对归属与对方代次，不要求仍为当前匹配。
func (p *wishPage) loadFlags(db *gorm.DB, ids []string, actor string, now time.Time) error {
	var rows []pageFlags
	err := db.Raw(`SELECT w.id,
 EXISTS(SELECT 1 FROM public.penalties x WHERE x.account_id=w.owner_id AND x.action_kind IN ('mute','ban')
 AND x.revoked_at IS NULL AND x.starts_at<=? AND (x.ends_at IS NULL OR x.ends_at>?)) AS penalized,
 EXISTS(SELECT 1 FROM public.content_restrictions r JOIN public.content_registry c ON c.id=r.content_id
 WHERE c.entity_id=w.id AND c.kind='wish' AND r.active) AS restricted,
 EXISTS(SELECT 1 FROM public.content_restrictions r JOIN public.content_registry c ON c.id=r.content_id
 WHERE c.entity_id=w.id AND c.kind='story' AND r.active) AS story_restricted,
 EXISTS(SELECT 1 FROM public.blocks b WHERE (b.owner_id=w.owner_id AND b.target_id=NULLIF(?,'')::uuid)
 OR (b.target_id=w.owner_id AND b.owner_id=NULLIF(?,'')::uuid)) AS blocked,
 EXISTS(SELECT 1 FROM public.story_versions s JOIN public.matches m ON m.id=s.source_match_id
 JOIN public.accounts a ON a.id=m.helper_id AND a.lifecycle='active' AND a.auth_epoch=s.peer_epoch
 WHERE s.wish_id=w.id AND s.story_version=w.current_story_version AND m.wish_id=w.id AND m.requester_id=w.owner_id) AS source_valid,
 EXISTS(SELECT 1 FROM public.applications a WHERE a.wish_id=w.id AND a.status IN ('pending_scan','pending_review','active','accepted')) AS has_applications
 FROM public.wishes w WHERE w.id IN ?`, now, now, actor, actor, ids).Scan(&rows).Error
	p.flags = make(map[string]pageFlags)
	for _, r := range rows {
		p.flags[r.ID] = r
	}
	return err
}

func (p *wishPage) loadSupport(db *gorm.DB, ids []string, actor string) error {
	var rows []struct {
		WishID string
		Support
	}
	err := activeSupports(db).Where("ws.wish_id IN ?", ids).Group("ws.wish_id").
		Select("ws.wish_id,count(*) AS support_count,bool_or(ws.account_id=NULLIF(?, '')::uuid) AS supported", actor).Scan(&rows).Error
	p.support = make(map[string]Support)
	for _, r := range rows {
		p.support[r.WishID] = r.Support
	}
	return err
}

func pageTask(ctx context.Context, db *gorm.DB, id string) (t entity.ModerationTask, err error) {
	if p := pageFrom(ctx); p != nil {
		var ok bool
		if t, ok = p.tasks[id]; !ok {
			err = gorm.ErrRecordNotFound
		}
		return
	}
	err = db.WithContext(ctx).Where("id=?", id).Take(&t).Error
	return
}

// loadPageSubjects 只装载当前版本、关系和资格，计数及后台搜索不需要本人互动。
func loadPageSubjects(db *gorm.DB, ids []string, own []entity.Wish, actor string, now time.Time) (*wishPage, []string, error) {
	p := &wishPage{}
	var err error
	if own == nil {
		p.wishes, err = contentquery.Index(db.Where("id IN ? AND draft_deleted_at IS NULL", ids), func(w entity.Wish) string { return w.ID })
		if err != nil {
			return nil, nil, err
		}
	} else {
		p.wishes = make(map[string]entity.Wish, len(own))
		for _, w := range own {
			p.wishes[w.ID] = w
			ids = append(ids, w.ID)
		}
	}
	if len(p.wishes) > 0 {
		if err = p.loadWishes(db, ids, actor, own != nil, now); err != nil {
			return nil, nil, err
		}
	} else {
		// 即使该批父愿全部失效，历史终态申请仍需读取本人的审核回执。
		p.tasks = make(map[string]entity.ModerationTask)
	}

	return p, ids, nil
}

// PreparePublicationPage 仅供已授权的后台读取在本次事务内分批复核公开素材。
// 批量装载不替代 ReadPublicationChain 对每条记录的公开资格与版本判断。
func PreparePublicationPage(ctx context.Context, db *gorm.DB, ids []string, now time.Time) (context.Context, error) {
	if len(ids) == 0 {
		return ctx, nil
	}
	if len(ids) > 100 {
		return nil, command.ErrInvalid
	}
	p, _, e := loadPageSubjects(db.WithContext(ctx), ids, nil, "", now)
	if e != nil {
		return nil, e
	}
	return context.WithValue(ctx, pageKey{}, p), nil
}
