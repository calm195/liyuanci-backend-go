package wish

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// BoxRead 在同一快照复核会话、活动时刻、心愿和任务版本。
func (s *Service) BoxRead(ctx context.Context, r BoxRequest) (out any, err error) {
	if command.TaskBoxReadsPaused(ctx) {
		return nil, command.ErrUnavailable
	}
	defer s.queryDone("task_box."+r.Op, r.RID, time.Now(), &err)
	ctx, cancel := context.WithTimeout(ctx, s.config.Command.Timeout)
	defer cancel()
	if r.Page < 1 || r.Page > 1000000 || r.Size < 1 || r.Size > 100 || r.ID != "" && !validWishID(r.ID) || r.EventID != "" && !validWishID(r.EventID) {
		return nil, command.ErrInvalid
	}
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var now time.Time
		if e := db.Raw("SELECT clock_timestamp()").Scan(&now).Error; e != nil {
			return e
		}
		actor := ""
		var failure error
		switch r.Op {
		case "history", "reviews", "events":
			if e := boxAdmin(ctx, db, r); e != nil {
				return e
			}
		case "mine", "thread", "private", "categories", "home", "public", "public_history", "public_event":
			if r.Token != "" || r.Op == "mine" || r.Op == "home" || r.Op == "private" {
				actor, failure = currentReader(ctx, db, r.Token, now)
				if failure != nil {
					return failure
				}
			}
		}
		switch r.Op {
		case "home":
			out, failure = s.boxHome(ctx, db, r, actor, now)
		case "categories":
			out, failure = s.boxCategories(ctx, db, r, actor, now)
		case "private":
			out, failure = s.privateBoxCard(ctx, db, r.ID, actor, now)
		case "public", "events":
			out, failure = boxEvents(db, r, now)
		case "public_history":
			out, failure = boxPublicHistory(db, r, now)
		case "public_event":
			out, failure = boxPublicEvent(db, r.ID, now)
		case "thread":
			a, e := s.readBoxWish(ctx, db, r.ID, actor, now)
			if e != nil {
				return e
			}
			out, failure = s.boxThread(ctx, db, r, a, actor, now)
		case "reviews":
			out, failure = s.boxReviews(ctx, db, r, now)
		case "history", "mine":
			out, failure = s.boxHistory(ctx, db, r, actor, now)
		case "photo":
			out, failure = s.boxPhoto(ctx, db, r, now, false)
		default:
			return command.ErrInvalid
		}
		return failure
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, boxError(err)
	}
	if photo, ok := out.(BoxPhoto); ok {
		// 大图解密期间可能发生撤回、改稿或撤岗。新快照复核后才把字节交给 HTTP 层。
		err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
			var now time.Time
			if e := db.Raw("SELECT clock_timestamp()").Scan(&now).Error; e != nil {
				return e
			}
			_, e := s.boxPhoto(ctx, db, r, now, true)
			return e
		}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
		if err != nil {
			clear(photo.Data)
			return nil, boxError(err)
		}
	}
	return out, nil
}

func (s *Service) readBoxWish(ctx context.Context, db *gorm.DB, id, actor string, now time.Time) (aggregate, error) {
	a, err := readAggregate(ctx, db, id, false)
	if err != nil {
		return a, err
	}
	if a.event == nil {
		return a, command.ErrNotFound
	}
	if actor != "" {
		denied, err := blocked(ctx, db, actor, a.row.OwnerID)
		if err != nil {
			return a, err
		}
		if denied {
			return a, command.ErrNotFound
		}
	}
	_, err = s.publicContent(ctx, "", now, a)
	return a, err
}

// boxVisible 在分页前过滤已失权作者、屏蔽关系、治理状态和未到公开时刻的正文。
func boxVisible(db *gorm.DB, a aggregate, actor string, now time.Time) *gorm.DB {
	return boxEligible(db, a, actor, now).Where("status='approved' AND visible_from<=?", now)
}

func boxEligible(db *gorm.DB, a aggregate, actor string, now time.Time) *gorm.DB {
	return boxAudience(db, actor, now).Where("wish_id=?", a.row.ID)
}

// 列表计数和楼层读取共用相同的作者资格及双向屏蔽规则。
func boxAudience(db *gorm.DB, actor string, now time.Time) *gorm.DB {
	return boxAudienceScope(db, actor, now, false)
}

func boxAudienceScope(db *gorm.DB, actor string, now time.Time, grouped bool) *gorm.DB {
	q := db.Model(&boxRow{}).Where("screening='clear'").
		Where("author_id IN (SELECT id FROM public.accounts WHERE lifecycle='active')").
		Where("NOT EXISTS(SELECT 1 FROM public.penalties p WHERE p.account_id=task_box_entries.author_id AND p.revoked_at IS NULL AND p.action_kind IN ('mute','ban') AND p.starts_at<=? AND (p.ends_at IS NULL OR p.ends_at>?))", now, now)
	q = q.Where(`nickname_version IS NULL OR EXISTS(SELECT 1 FROM public.whisper_nickname_versions n
 WHERE n.account_id=task_box_entries.author_id AND n.nickname_version=task_box_entries.nickname_version
 AND n.review_state='approved' AND n.revoked_at IS NULL AND n.public_label IS NOT NULL
 AND NOT EXISTS(SELECT 1 FROM public.content_restrictions x WHERE x.content_id=n.content_registry_id AND x.active)
 AND NOT EXISTS(SELECT 1 FROM public.privacy_holds h WHERE h.target_kind='whisper_nickname' AND h.target_id=n.content_registry_id AND h.status='active'))`)
	if actor != "" {
		q = q.Where(`NOT EXISTS(SELECT 1 FROM public.blocks b WHERE
 (b.owner_id=task_box_entries.author_id AND b.target_id=?) OR
 (b.target_id=task_box_entries.author_id AND b.owner_id=?))`, actor, actor)
	}
	// 将双向屏蔽关系展开为有向边，允许按投递人和题面一次反连接，避免逐投递查询题主。
	if grouped {
		return q.Where(`NOT EXISTS(SELECT 1 FROM (
 SELECT owner_id AS actor,target_id AS other FROM public.blocks
 UNION ALL SELECT target_id,owner_id FROM public.blocks
 ) b JOIN public.wishes w ON w.owner_id=b.other
 WHERE w.id=task_box_entries.wish_id AND b.actor=task_box_entries.author_id)`)
	}
	return q.Where(`NOT EXISTS(SELECT 1 FROM public.blocks b JOIN public.wishes w ON w.id=task_box_entries.wish_id WHERE
 (b.owner_id=task_box_entries.author_id AND b.target_id=w.owner_id) OR
 (b.target_id=task_box_entries.author_id AND b.owner_id=w.owner_id))`)
}

func (s *Service) boxLabeledItem(ctx context.Context, row boxRow, actor string, labels boxLabelScope) (boxMap, error) {
	p, err := s.boxDecode(ctx, row)
	if err != nil {
		return nil, err
	}
	if p.Images == nil {
		p.Images = []string{}
	}
	item := boxMap{"id": row.ID, "status": row.Status, "type": row.Type, "version": row.Version, "body": p.Body, "label": labels.label(row, p), "kind": row.Kind, "image_ids": p.Images, "mine": actor == row.AuthorID, "created_at": row.CreatedAt}
	if row.Type == "feedback" && row.Status == "rejected" && actor == row.AuthorID && p.Rejection != "" {
		item["reason"] = p.Rejection
	}
	return item, nil
}

func (s *Service) boxThread(ctx context.Context, db *gorm.DB, r BoxRequest, a aggregate, actor string, now time.Time) (boxMap, error) {
	mine := []boxMap{}
	if actor != "" && actor != a.row.OwnerID {
		var own []boxRow
		if err := db.Select("id,type,status,version,revision,sealed_preview_version").Where("wish_id=? AND author_id=? AND type='task'", a.row.ID, actor).Order("created_at DESC,id").Find(&own).Error; err != nil {
			return nil, err
		}
		for _, row := range own {
			mine = append(mine, boxReadReceipt(ctx, row))
		}
	}
	result := boxMap{"event": viewEvent(*a.event, now), "items": []boxMap{}, "mine": mine, "page": r.Page, "page_size": r.Size}
	if TaskBoxReadV2(ctx) {
		if actor != "" && actor != a.row.OwnerID {
			allowed, err := wishCommentActorAllowed(ctx, db, actor, a.row.OwnerID, now)
			if err != nil {
				return nil, err
			}
			if len(mine) > 0 || allowed && TaskBoxPhase(*a.event, now) == "collecting" {
				quota, err := boxQuota(db, a.row.ID, actor)
				if err != nil {
					return nil, err
				}
				result["quota"] = quota
			}
		}
		if now.Before(a.event.OpensAt) {
			return result, s.sealedCards(ctx, db, r, a, actor, now, result)
		}
		if r.ListVersion != "" {
			return nil, command.ErrVersionConflict
		}
	}
	if now.Before(a.event.OpensAt) {
		return result, nil
	}
	// 撤回楼只在仍有可见回复时保留占位。子查询与回复读取共用同一可见范围。
	replies := boxVisible(db, a, actor, now).Select("parent_id,parent_version").Where("type='reply'")
	q := boxEligible(db, a, actor, now).Where("type='task' AND visible_from<=?", now).
		Where("status='approved' OR (status='withdrawn' AND (id,revision) IN (?))", replies)
	// 分页条目包含撤回占位，公开任务数与完成数必须排除占位并跨页汇总。
	done := boxVisible(db, a, actor, now).Select("parent_id,parent_version").Where("type='feedback'")
	var counts struct{ Total, TaskCount, CompletedCount int64 }
	if err := q.Session(&gorm.Session{}).Select(`COUNT(*) AS total,
 COUNT(*) FILTER (WHERE status='approved') AS task_count,
 COUNT(*) FILTER (WHERE status='approved' AND (id,revision) IN (?)) AS completed_count`, done).Scan(&counts).Error; err != nil {
		return nil, err
	}
	var tasks []boxRow
	if err := q.Order("visible_from DESC,id").Offset((r.Page - 1) * r.Size).Limit(r.Size).Find(&tasks).Error; err != nil {
		return nil, err
	}
	result["total"] = counts.Total
	result["task_count"] = counts.TaskCount
	result["completed_count"] = counts.CompletedCount
	items, err := s.boxTrees(ctx, db, a, tasks, actor, now)
	result["items"] = items
	return result, err
}

// boxTrees 按当前页的根楼批量读取回复和反馈，禁止将旧反馈移到改稿后的任务。
func (s *Service) boxTrees(ctx context.Context, db *gorm.DB, a aggregate, tasks []boxRow, actor string, now time.Time) ([]boxMap, error) {
	items := make([]boxMap, 0, len(tasks))
	ids := []string{}
	labels, err := s.boxLabels(ctx, db, tasks, now)
	if err != nil {
		return nil, err
	}
	index := map[string]int{}
	for i, row := range tasks {
		var item boxMap
		var err error
		if row.Status == "withdrawn" {
			item = boxReceipt(row, false)
		} else {
			item, err = s.boxLabeledItem(ctx, row, actor, labels)
		}
		if err != nil {
			return nil, err
		}
		item["replies"] = []boxMap{}
		index[row.ID] = i
		ids = append(ids, row.ID)
		items = append(items, item)
	}
	if len(ids) == 0 {
		return items, nil
	}
	var children []boxRow
	if err := boxVisible(db, a, actor, now).Where("parent_id IN ? AND type IN ('reply','feedback')", ids).Order("created_at,id").Find(&children).Error; err != nil {
		return nil, err
	}
	if actor == a.row.OwnerID {
		var own []boxRow
		if err := db.Raw(`SELECT * FROM (
 SELECT DISTINCT ON (parent_id,parent_version) * FROM public.task_box_entries
 WHERE parent_id IN ? AND author_id=? AND type='feedback'
 ORDER BY parent_id,parent_version,created_at DESC,id
 ) latest WHERE status IN ('pending','rejected')`, ids, actor).Scan(&own).Error; err != nil {
			return nil, err
		}
		children = append(children, own...)
	}
	labels, err = s.boxLabels(ctx, db, children, now)
	if err != nil {
		return nil, err
	}
	for _, row := range children {
		i := index[*row.ParentID]
		if row.ParentVersion != tasks[i].Revision || (tasks[i].Status == "withdrawn" && row.Type != "reply") {
			continue
		}
		item, err := s.boxLabeledItem(ctx, row, actor, labels)
		if err != nil {
			return nil, err
		}
		if row.Type == "reply" {
			items[i]["replies"] = append(items[i]["replies"].([]boxMap), item)
		} else if items[i]["feedback"] == nil {
			items[i]["feedback"] = item
		}
	}
	return items, nil
}

// boxList 对已授权的候选计数，只为当前页加载正文、反馈和回复。
type boxList struct {
	request BoxRequest
	total   int
	items   []boxMap
}

func (l *boxList) include() bool {
	offset := (l.request.Page - 1) * l.request.Size
	l.total++
	return l.total > offset && l.total <= offset+l.request.Size
}

func (l *boxList) page() boxMap {
	if l.items == nil {
		l.items = []boxMap{}
	}
	return boxMap{"items": l.items, "total": l.total, "page": l.request.Page, "page_size": l.request.Size}
}

// boxReviewScope 审核列表、处置和待审图共用当前资格。举报只关联可见的本版目标。
// 根楼撤回但仍保留公开回复时，回复仍可举报，不可经举报重新读取根楼原文。
func boxReviewScope(db *gorm.DB, now time.Time) *gorm.DB {
	return reviewScope(db, now, false)
}

func reviewScope(db *gorm.DB, now time.Time, grouped bool) *gorm.DB {
	roots := boxAudienceScope(db, "", now, grouped).Select("id,revision,status").
		Where("type='task' AND visible_from<=? AND status IN ('approved','withdrawn')", now)
	parents := boxAudienceScope(db, "", now, grouped).Select("id,revision").
		Where("status='approved' AND visible_from<=?", now).
		Where(`parent_id IS NULL OR EXISTS(
 SELECT 1 FROM (?) roots WHERE roots.id=task_box_entries.parent_id
 AND roots.revision=task_box_entries.parent_version
 AND (roots.status='approved' OR task_box_entries.type='reply'))`, roots)
	return boxAudienceScope(db, "", now, grouped).Where("type IN ('task','feedback','reply','report')").
		Where("parent_id IS NULL OR (parent_id,parent_version) IN (?)", parents)
}

func (s *Service) boxReviews(ctx context.Context, db *gorm.DB, r BoxRequest, now time.Time) (any, error) {
	if r.Status == "" {
		r.Status = "pending"
	}
	if !slices.Contains([]string{"pending", "approved", "rejected", "removed"}, r.Status) ||
		!slices.Contains([]string{"", "task", "feedback", "reply", "report"}, r.Type) {
		return nil, command.ErrInvalid
	}
	q := reviewScope(db, now, contentquery.BatchEnabled(ctx)).Where("status=?", r.Status)
	if r.Type != "" {
		q = q.Where("type=?", r.Type)
	}
	var ids []string
	var wishes map[string]boxMap
	var err error
	list := boxList{request: r}
	if contentquery.BatchEnabled(ctx) {
		ids, wishes, list.total, err = s.reviewPage(ctx, db, q.Session(&gorm.Session{}), r, now)
	} else {
		ids, wishes, list.total, err = s.originalReviewPage(ctx, db, q.Select("id,wish_id"), r, now)
	}
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return list.page(), nil
	}
	var page []boxRow
	if err := db.Where("id IN ?", ids).Order("created_at DESC,id").Find(&page).Error; err != nil {
		return nil, err
	}
	var parents []boxRow
	if err := db.Where("id IN (SELECT parent_id FROM public.task_box_entries WHERE id IN ?)", ids).Find(&parents).Error; err != nil {
		return nil, err
	}
	targets := map[string]boxRow{}
	for _, parent := range parents {
		targets[parent.ID] = parent
	}
	labels, err := s.boxLabels(ctx, db, page, now)
	if err != nil {
		return nil, err
	}
	for _, row := range page {
		item, err := s.boxLabeledItem(ctx, row, "", labels)
		if TaskBoxReadV2(ctx) && newCard(row) && err == nil {
			item["sealed_preview_version"] = 1
		}
		if err != nil {
			return nil, err
		}
		for k, v := range wishes[row.WishID] {
			item[k] = v
		}
		if row.ParentID != nil {
			parent, ok := targets[*row.ParentID]
			if !ok {
				return nil, command.ErrNotFound
			}
			p, err := s.boxDecode(ctx, parent)
			if err != nil {
				return nil, err
			}
			item["task_id"] = parent.ID
			item["task_version"] = parent.Version
			item["task_body"] = p.Body
			item["target_type"] = parent.Type
			item["target_body"] = p.Body
			if row.Type == "report" && p.Images != nil {
				item["image_ids"] = p.Images
			}
		}
		list.items = append(list.items, item)
	}
	return list.page(), nil
}

// 当前页出题记录先批量筛出本人的可见楼，再加载回复与完成标记。
func (s *Service) boxSent(ctx context.Context, db *gorm.DB, list *boxList, base boxMap, a aggregate, actor string, now time.Time) error {
	var rows []boxRow
	if err := db.Select("id,status,version,revision,type,visible_from,screening,sealed_preview_version").Where("wish_id=? AND author_id=? AND type='task'", a.row.ID, actor).Order("created_at DESC,id").Find(&rows).Error; err != nil {
		return err
	}
	ids := []string{}
	byID := map[string]boxMap{}
	for i, row := range rows {
		if !list.include() {
			continue
		}
		item := boxReadReceipt(ctx, row)
		item["ordinal"] = len(rows) - i
		for _, k := range []string{"wish_id", "title", "event_id", "event_name", "phase", "opens_at"} {
			item[k] = base[k]
		}
		list.items = append(list.items, item)
		if boxLive(row, now) && !now.Before(a.event.OpensAt) {
			ids = append(ids, row.ID)
			byID[row.ID] = item
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var visible []boxRow
	if err := boxVisible(db, a, actor, now).Where("id IN ?", ids).Find(&visible).Error; err != nil {
		return err
	}
	trees, err := s.boxTrees(ctx, db, a, visible, actor, now)
	if err != nil {
		return err
	}
	for i, row := range visible {
		byID[row.ID]["task"] = trees[i]
	}
	return nil
}

func (s *Service) boxHistory(ctx context.Context, db *gorm.DB, r BoxRequest, actor string, now time.Time) (any, error) {
	q := db.Model(&entity.Wish{}).Where("task_box_event_id IS NOT NULL AND draft_deleted_at IS NULL")
	sender := r.Op == "mine" && r.Role == "sender"
	var event boxEvent
	if r.Op == "history" {
		if err := db.Take(&event, "id=?", r.ID).Error; err != nil {
			return nil, err
		}
		if !slices.Contains([]string{"", "done", "todo"}, r.Completion) || r.Completion != "" && now.Before(event.OpensAt) {
			return nil, command.ErrInvalid
		}
		q = q.Where("task_box_event_id=?", r.ID)
	} else {
		if r.Completion != "" {
			return nil, command.ErrInvalid
		}
		if r.EventID != "" {
			q = q.Where("task_box_event_id=?", r.EventID)
		}
		if sender {
			q = q.Where("id IN (SELECT wish_id FROM public.task_box_entries WHERE author_id=? AND type='task')", actor)
		} else if r.Role == "owner" {
			q = q.Where("owner_id=?", actor)
		} else {
			return nil, command.ErrInvalid
		}
	}
	var wishes []entity.Wish
	if err := q.Order("created_at DESC,id").Find(&wishes).Error; err != nil {
		return nil, err
	}
	list := boxList{request: r}
	for _, w := range wishes {
		// 未公开心愿只在本人发起列表给出审核进度，绝不复用任务、历史或投递者的公开投影。
		if r.Op == "mine" && r.Role == "owner" && w.OwnerID == actor && w.State == string(PendingReview) {
			a, err := readAggregate(ctx, db, w.ID, false)
			if err != nil {
				return nil, err
			}
			stage, err := ownReviewStage(ctx, db, a, now)
			if err != nil {
				return nil, err
			}
			if stage == "" || a.event == nil || w.OperationalHidden {
				continue
			}
			content, err := s.readWishContent(ctx, a)
			if err != nil {
				return nil, err
			}
			if strings.Contains(content.Title, r.Query) && list.include() {
				list.items = append(list.items, boxMap{
					"id": w.ID, "wish_id": w.ID, "event_id": a.event.ID, "event_name": a.event.Name,
					"phase": TaskBoxPhase(*a.event, now), "opens_at": a.event.OpensAt,
					"title": contentTitle(content.Title), "version": w.Version, "status": w.State, "review_stage": stage,
				})
			}
			continue
		}
		a, err := s.readBoxWish(ctx, db, w.ID, actor, now)
		if errors.Is(err, command.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		title := publicTitle(a.content)
		label := s.publicAuthor(ctx, a, a.snapshot.Review.Tags).Nickname
		if !strings.Contains(title+" "+label, r.Query) {
			continue
		}
		base := boxMap{"id": w.ID, "wish_id": w.ID, "title": title, "event_id": a.event.ID, "event_name": a.event.Name, "phase": TaskBoxPhase(*a.event, now), "opens_at": a.event.OpensAt, "version": w.Version, "status": w.State}
		if sender {
			if err = s.boxSent(ctx, db, &list, base, a, actor, now); err != nil {
				return nil, err
			}
			continue
		}
		if r.Completion == "" && !list.include() {
			continue
		}
		if r.Op == "history" {
			base["owner_label"] = label
			base["body"] = a.content.PublicBody
			if !now.Before(event.OpensAt) {
				var tasks []boxRow
				if err = boxVisible(db, a, "", now).Where("type='task'").Order("visible_from,id").Find(&tasks).Error; err != nil {
					return nil, err
				}
				trees, err := s.boxTrees(ctx, db, a, tasks, "", now)
				if err != nil {
					return nil, err
				}
				done := 0
				for _, t := range trees {
					if t["feedback"] != nil {
						done++
					}
				}
				if r.Completion == "done" && done == 0 || r.Completion == "todo" && len(trees) == done {
					continue
				}
				if r.Completion != "" && !list.include() {
					continue
				}
				base["tasks"] = trees
				var comments []struct {
					ID   string `json:"id"`
					Body string `json:"body"`
				}
				if err = visibleWishComments(ctx, db, now).Select("c.id,cv.public_body AS body").Where("c.wish_id=?", w.ID).Order("c.published_at,c.id").Scan(&comments).Error; err != nil {
					return nil, err
				}
				if len(comments) > 0 {
					base["comments"] = comments
				}
			}
		}
		list.items = append(list.items, base)
	}
	page := list.page()
	if r.Op == "mine" && !sender && TaskBoxReadV2(ctx) {
		if err := boxAddPageProgress(ctx, db, list.items, actor, now); err != nil {
			return nil, err
		}
	}
	if r.Op == "history" {
		var logs []entity.TaskBoxLog
		if err := db.Select("action,created_at,version,snapshot").Where("event_id=? AND entry_id IS NULL", event.ID).Order("version DESC").Find(&logs).Error; err != nil {
			return nil, err
		}
		page["event"] = viewEvent(event, now)
		// 仅投影配置快照中的公开字段，不返回操作员标识、审核理由及原始快照。
		history := make([]boxMap, 0, len(logs))
		for _, log := range logs {
			var prior boxEvent
			if err := json.Unmarshal(log.Snapshot, &prior); err != nil {
				return nil, err
			}
			history = append(history, boxMap{
				"action": log.Action, "version": log.Version, "created_at": log.CreatedAt,
				"enabled": prior.Enabled, "name": prior.Name, "description": prior.Description,
				"starts_at": prior.StartsAt, "opens_at": prior.OpensAt,
				"category": prior.Category, "tag": prior.Tag, "kinds": prior.Kinds,
			})
		}
		page["logs"] = history
	}
	return page, nil
}

// BoxPhoto 只返回已经过读取资格核验的解密图像。
type BoxPhoto struct {
	Data  []byte
	Media string
}

func (s *Service) boxPhoto(ctx context.Context, db *gorm.DB, r BoxRequest, now time.Time, checkOnly bool) (any, error) {
	if !validWishID(r.Query) || r.Status == "" {
		return nil, command.ErrInvalid
	}
	var image boxRow
	query := db
	if checkOnly {
		query = db.Omit("payload")
	}
	err := query.Take(&image, "id=?", r.ID).Error
	if err != nil || image.Type != "image" || image.Status != "approved" {
		return nil, command.ErrNotFound
	}
	actor := ""
	review := false
	if r.Token != "" {
		actor, err = currentReader(ctx, db, r.Token, now)
		if err != nil {
			r.Op = "reviews"
			if boxAdmin(ctx, db, r) == nil {
				review = true
			} else {
				r.Op = "history"
				if err = boxAdmin(ctx, db, r); err != nil {
					return nil, err
				}
			}
			actor = ""
		}
	}
	a, err := s.readBoxWish(ctx, db, image.WishID, actor, now)
	if err != nil {
		return nil, err
	}
	task, err := boxEntry(db, *image.ParentID)
	if err != nil || !boxLive(task, now) || task.Revision != image.ParentVersion {
		return nil, command.ErrNotFound
	}
	var readable int64
	if err = boxVisible(db, a, actor, now).Where("id=?", task.ID).Count(&readable).Error; err != nil {
		return nil, err
	}
	if readable != 1 {
		return nil, command.ErrNotFound
	}
	if err = boxCheckTarget(ctx, db, task, actor, a.row.OwnerID, now); err != nil {
		return nil, err
	}
	var feeds []boxRow
	q := db.Where("type='feedback' AND parent_id=? AND parent_version=?", task.ID, task.Revision)
	if r.Query != "" {
		if !validWishID(r.Query) {
			return nil, command.ErrInvalid
		}
		q = q.Where("id=?", r.Query)
	}
	if err = q.Find(&feeds).Error; err != nil {
		return nil, err
	}
	for _, f := range feeds {
		if r.Status != "" && strconv.FormatInt(f.Version, 10) != r.Status {
			continue
		}
		if !boxLive(f, now) && !(f.Status == "pending" && (review && f.Screening == "clear" || actor == image.AuthorID)) {
			continue
		}
		// 读取图片也必须满足反馈本身的治理、失权和屏蔽条件。
		var eligible int64
		if err = boxAudience(db, actor, now).Where("id=?", f.ID).Count(&eligible).Error; err != nil {
			return nil, err
		}
		if eligible != 1 && !(actor == f.AuthorID && f.Status == "pending" && f.Screening == "queued") {
			continue
		}
		p, err := s.boxDecode(ctx, f)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(p.Images, r.ID) {
			continue
		}
		if checkOnly {
			return nil, nil
		}
		photo, err := s.boxDecode(ctx, image)
		if err != nil {
			return nil, err
		}
		data := photo.Data
		switch r.Type {
		case "thumbnail":
			data = photo.Thumbnail
		case "preview":
			data = photo.Preview
		case "original", "":
		default:
			return nil, command.ErrInvalid
		}
		if len(data) == 0 {
			return nil, command.ErrNotFound
		}
		return BoxPhoto{data, http.DetectContentType(data)}, nil
	}
	return nil, command.ErrNotFound
}

// CheckBoxImage 在直传预约前校验任务版本和愿主，实际安装仍在持锁写命令内复核。
func (s *Service) CheckBoxImage(ctx context.Context, token, value string) error {
	if command.TaskBoxWritesPaused(ctx, "image") {
		return command.ErrUnavailable
	}
	id, version, _ := strings.Cut(value, ":")
	if !TaskBoxSupported(ctx) || !validWishID(id) || !s.ImagesEnabled() {
		return command.ErrInvalid
	}
	return s.readTransaction(ctx, func(db *gorm.DB, now time.Time) error {
		actor, err := currentReader(ctx, db, token, now)
		if err != nil {
			return err
		}
		row, err := boxEntry(db, id)
		if err != nil {
			return err
		}
		if row.Type != "task" || !boxLive(row, now) || version != strconv.FormatInt(row.Version, 10) {
			return command.ErrNotFound
		}
		a, err := s.readBoxWish(ctx, db, row.WishID, actor, now)
		if err != nil {
			return err
		}
		if actor != a.row.OwnerID {
			return command.ErrForbidden
		}
		var count int64
		if err = boxVisible(db, a, actor, now).Where("id=?", row.ID).Count(&count).Error; err != nil {
			return err
		}
		if count != 1 {
			return command.ErrNotFound
		}
		return boxCheckTarget(ctx, db, row, actor, actor, now)
	})
}

func (s *Service) originalReviewPage(ctx context.Context, db, q *gorm.DB, r BoxRequest, now time.Time) ([]string, map[string]boxMap, int, error) {
	var rows []boxRow
	if err := q.Order("created_at DESC,id").Find(&rows).Error; err != nil {
		return nil, nil, 0, err
	}
	list := boxList{request: r}
	// 同一心愿下多次投递只检查一次题面，缓存限制在本次授权快照内。
	wishes := map[string]boxMap{}
	ids := []string{}
	for _, row := range rows {
		meta, ok := wishes[row.WishID]
		if !ok {
			a, err := s.readBoxWish(ctx, db, row.WishID, "", now)
			if err != nil && !errors.Is(err, command.ErrNotFound) {
				return nil, nil, 0, err
			}
			if err == nil {
				meta = boxMap{"title": publicTitle(a.content), "wish_id": row.WishID, "event_name": a.event.Name, "opens_at": a.event.OpensAt}
			}
			wishes[row.WishID] = meta
		}
		if meta != nil && list.include() && !r.CountOnly {
			ids = append(ids, row.ID)
		}
	}

	return ids, wishes, list.total, nil
}
