package wish

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
)

type applicantFlags struct {
	ID                 string
	Restricted         bool
	RegistryID, Status string
}

type participantFlags struct {
	ID               string
	Allowed, Blocked bool
	Epoch            int64
}

// 我的申请与愿主未读提示都按同一份 ApplicationEligible 复核，保留动态失效和历史限制。
func (p *wishPage) loadApplications(db *gorm.DB, ids []string, actor string, now time.Time, apps []entity.Application, own bool) error {
	var err error
	p.matches, err = contentquery.Index(db.Where("wish_id IN ? AND status='current'", ids), func(m entity.Match) string { return m.WishID })
	if err != nil {
		return err
	}
	peers := []string{actor}
	if own {
		if err = p.loadOwnerState(db, ids, actor, &apps); err != nil {
			return err
		}
		for _, m := range p.matches {
			peers = append(peers, m.HelperID)
		}
		for _, a := range apps {
			peers = append(peers, a.ApplicantID)
		}
	} else {
		for _, w := range p.wishes {
			peers = append(peers, w.OwnerID)
		}
	}
	// 每个涉及的账号对均含当前读者。屏蔽双向检查，处罚按同一事务的业务时刻核验。
	var people []participantFlags
	err = db.Raw(`SELECT a.id,a.auth_epoch AS epoch,
 a.lifecycle='active' AND a.verification='verified' AND NOT EXISTS (
 SELECT 1 FROM public.penalties x WHERE x.account_id=a.id AND x.action_kind IN ('mute','ban')
 AND x.revoked_at IS NULL AND x.starts_at<=? AND (x.ends_at IS NULL OR x.ends_at>?)) AS allowed,
 EXISTS (SELECT 1 FROM public.blocks b WHERE (b.owner_id=a.id AND b.target_id=?)
 OR (b.target_id=a.id AND b.owner_id=?)) AS blocked
 FROM public.accounts a WHERE a.id IN ?`, now, now, actor, actor, peers).Scan(&people).Error
	if err != nil {
		return err
	}
	p.actor = actor
	p.people = make(map[string]participantFlags)
	for _, r := range people {
		p.people[r.ID] = r
	}
	if len(apps) == 0 {
		return nil
	}
	var taskIDs, appIDs []string
	for _, a := range apps {
		appIDs = append(appIDs, a.ID)
		if a.ReviewTaskID != nil {
			taskIDs = append(taskIDs, *a.ReviewTaskID)
		}
	}
	var tasks []entity.ModerationTask
	if err = db.Where("id IN ?", taskIDs).Find(&tasks).Error; err != nil {
		return err
	}
	for _, t := range tasks {
		p.tasks[t.ID] = t
	}
	var flags []applicantFlags
	err = db.Raw(`SELECT a.id,c.id AS registry_id,c.status,
 EXISTS(SELECT 1 FROM public.content_registry h JOIN public.content_restrictions r ON r.content_id=h.id
 WHERE h.kind='application' AND h.entity_id=a.id AND r.active) AS restricted
 FROM public.applications a LEFT JOIN public.content_registry c ON c.kind='application'
 AND c.entity_id=a.id AND c.content_version=a.content_version WHERE a.id IN ?`, appIDs).Scan(&flags).Error
	if err != nil {
		return err
	}
	p.applicants = make(map[string]applicantFlags)
	for _, r := range flags {
		p.applicants[r.ID] = r
	}
	return nil
}

func (p *wishPage) loadOwnerState(db *gorm.DB, ids []string, actor string, apps *[]entity.Application) error {
	var tasks, attention []string
	for id := range p.tasks {
		tasks = append(tasks, id)
	}
	if len(tasks) > 0 {
		if err := db.Table("public.work_items").Where("status='attention' AND kind='wish_review' AND target_id IN ?", tasks).Pluck("target_id", &attention).Error; err != nil {
			return err
		}
	}
	p.attention = make(map[string]bool)
	for _, id := range attention {
		p.attention[id] = true
	}
	// 同一快照的资格查询已经检查过包含 active 的申请集合。
	var candidates []string
	for _, id := range ids {
		if p.flags[id].HasApplications {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	// 未读数只需资格和版本字段，避免将全部在途申请的留言密文载入内存。
	if err := db.Model(&entity.Application{}).
		Select("id,wish_id,applicant_id,status,content_version,wish_content_version,owner_epoch,review_task_id").
		Where("wish_id IN ? AND status='active'", candidates).
		Where("EXISTS (?)", unreadApplicationNotices(db, actor).Select("1").Where("n.target_ref=applications.id")).Find(apps).Error; err != nil {
		return err
	}
	p.unread = make(map[string][]entity.Application)
	for _, a := range *apps {
		p.unread[a.WishID] = append(p.unread[a.WishID], a)
	}
	return nil
}

func currentMatches(ctx context.Context, db *gorm.DB, id string) (matches []entity.Match, err error) {
	if p := pageFrom(ctx); p != nil {
		if m, ok := p.matches[id]; ok {
			matches = append(matches, m)
		}
		return
	}
	err = db.WithContext(ctx).Where("wish_id=? AND status='current'", id).Find(&matches).Error
	return
}
