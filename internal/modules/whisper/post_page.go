package whisper

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

type postPageKey struct{}

type postFlags struct {
	ID                                       string
	Privacy, Restricted, Isolated, Penalized bool
	NamedMissing, Unsafe, HasAlias, Reviewed bool
}

type postPage struct {
	posts          map[string]entity.WhisperPost
	versions       map[string]entity.WhisperPostVersion
	owners         map[string]entity.Account
	flags          map[string]postFlags
	comments, hugs map[string]int64
	mine           map[string]entity.WhisperHug
	commentAllowed *bool
}

func postsFrom(ctx context.Context) *postPage {
	page, _ := ctx.Value(postPageKey{}).(*postPage)
	return page
}

// 只读当前公开版所需列。匿名码占用和水位仍由 fixedIdentity 按原顺序复核。
func preparePosts(ctx context.Context, db *gorm.DB, batch []contentquery.Candidate, now time.Time, viewer string) (context.Context, error) {
	p := &postPage{}
	ids := make([]string, len(batch))
	for i, c := range batch {
		ids[i] = c.ID
	}
	var err error
	p.posts, err = contentquery.Index(db.Where("id IN ?", ids), func(r entity.WhisperPost) string { return r.ID })
	if err != nil {
		return nil, err
	}
	var versions [][]any
	var owners []string
	for _, r := range p.posts {
		versions = append(versions, []any{r.ID, r.CurrentContentVersion})
		owners = append(owners, r.OwnerID)
	}
	if len(versions) == 0 {
		return context.WithValue(ctx, postPageKey{}, p), nil
	}
	q := db.Select("post_id,content_version,content_registry_id,identity_mode,nickname_version,review_state,review_task_id,school_related,public_title,public_identity,public_body,public_topics,public_title_topics,verification_waiver_version").
		Where("(post_id,content_version) IN ?", versions)
	p.versions, err = contentquery.Index(q, func(r entity.WhisperPostVersion) string { return r.PostID })
	if err != nil {
		return nil, err
	}
	p.owners, err = contentquery.Index(db.Where("id IN ?", owners), func(r entity.Account) string { return r.ID })
	if err != nil {
		return nil, err
	}
	if err = p.readFlags(db, now, ids); err != nil {
		return nil, err
	}
	p.comments, err = postCounts(visibleComments(db, now).Where("(c.post_id,c.parent_content_version) IN ?", versions), "c.post_id")
	if err != nil {
		return nil, err
	}
	p.hugs, err = postCounts(activeHugs(db, now).Where("h.post_id IN ?", ids), "h.post_id")
	if err != nil {
		return nil, err
	}
	if viewer != "" {
		p.mine, err = contentquery.Index(db.Where("post_id IN ? AND actor_id=?", ids, viewer), func(r entity.WhisperHug) string { return r.PostID })
		if err != nil {
			return nil, err
		}
	}
	return context.WithValue(ctx, postPageKey{}, p), nil
}

func postCounts(q *gorm.DB, column string) (map[string]int64, error) {
	var rows []struct {
		ID    string
		Total int64
	}
	if err := q.Select(column + " AS id,count(*) AS total").Group(column).Scan(&rows).Error; err != nil {
		return nil, err
	}
	result := make(map[string]int64)
	for _, r := range rows {
		result[r.ID] = r.Total
	}
	return result, nil
}

// 必须同时判断历史限制、精确昵称版本和本轮涉校人工审批。缺少昵称与昵称不可用沿用不同错误。
func (p *postPage) readFlags(db *gorm.DB, now time.Time, ids []string) error {
	var rows []postFlags
	err := db.Raw(`SELECT p.id,
 EXISTS(SELECT 1 FROM public.privacy_holds WHERE target_kind='whisper_post' AND target_id=p.id AND status='active') AS privacy,
 EXISTS(SELECT 1 FROM public.content_restrictions x JOIN public.content_registry c ON c.id=x.content_id
 WHERE c.kind='whisper_post' AND c.entity_id=p.id AND x.active) AS restricted,
 EXISTS(SELECT 1 FROM public.content_restrictions x JOIN public.content_registry c ON c.id=x.content_id
 WHERE c.kind='whisper_post' AND c.entity_id=p.id AND x.active AND x.kind='crisis') AS isolated,
 EXISTS(SELECT 1 FROM public.penalties x WHERE x.account_id=p.owner_id AND x.revoked_at IS NULL AND x.action_kind IN ('mute','ban')
 AND x.starts_at<=? AND (x.ends_at IS NULL OR x.ends_at>?)) AS penalized,
 v.nickname_version IS NOT NULL AND n.account_id IS NULL AS named_missing,
 n.account_id IS NOT NULL AND (n.revoked_at IS NOT NULL OR n.review_state<>'approved' OR n.public_label IS NULL
 OR EXISTS(SELECT 1 FROM public.content_restrictions WHERE content_id=n.content_registry_id AND active)
 OR EXISTS(SELECT 1 FROM public.privacy_holds WHERE target_kind='whisper_nickname' AND target_id=n.content_registry_id AND status='active')) AS unsafe,
 EXISTS(SELECT 1 FROM public.whisper_aliases WHERE post_id=p.id AND actor_id=p.owner_id) AS has_alias,
 EXISTS(SELECT 1 FROM public.moderation_tasks t JOIN public.content_registry c ON c.id=t.content_id
 WHERE t.id=v.review_task_id AND c.id=v.content_registry_id AND c.kind='whisper_post' AND c.entity_id=p.id
 AND c.content_version=v.content_version AND t.content_version=c.content_version
 AND t.status='approved' AND t.decision='approved' AND t.reviewer_id IS NOT NULL) AS reviewed
 FROM public.whisper_posts p JOIN public.whisper_post_versions v ON v.post_id=p.id AND v.content_version=p.current_content_version
 LEFT JOIN public.whisper_nickname_versions n ON n.account_id=p.owner_id AND n.nickname_version=v.nickname_version
 WHERE p.id IN ?`, now, now, ids).Scan(&rows).Error
	p.flags = make(map[string]postFlags)
	for _, r := range rows {
		p.flags[r.ID] = r
	}
	return err
}

func (p *postPage) aggregate(id string) (aggregate, error) {
	r, ok := p.posts[id]
	if !ok {
		return aggregate{}, command.ErrNotFound
	}
	f := p.flags[id]
	a := aggregate{post: r, version: p.versions[id], owner: p.owners[r.OwnerID], privacy: f.Privacy, isolated: f.Isolated, restricted: f.Restricted || f.Unsafe}
	if a.version.PostID == "" || a.owner.ID == "" {
		return a, gorm.ErrRecordNotFound
	}
	if f.NamedMissing {
		return a, ErrNicknameNotReady
	}
	if !f.HasAlias {
		return a, gorm.ErrRecordNotFound
	}
	return a, nil
}
