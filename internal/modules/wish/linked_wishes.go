package wish

import (
	"context"
	"database/sql"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// LinkedRequest 独立定位历史岗查询的期次、公开心愿和可见楼层。
type LinkedRequest struct {
	BoxRequest
	Part, WishID, TaskID string
	ExpectedVersion      int64
}

// LinkedWishes 在同一快照中核对历史岗位、公开资格与开盒阶段。
func (s *Service) LinkedWishes(ctx context.Context, r LinkedRequest) (out boxMap, err error) {
	defer s.queryDone("task_box.linked_"+r.Part, r.RID, time.Now(), &err)
	if !TaskBoxReadV2(ctx) || !TaskBoxSupported(ctx) {
		return nil, command.ErrClientUpgradeRequired
	}
	r.Query = strings.TrimSpace(r.Query)
	if !validWishID(r.ID) || r.Part != "list" && !validWishID(r.WishID) || r.Part == "replies" && !validWishID(r.TaskID) || r.Page < 1 || r.Page > 1000000 || r.Size < 1 || r.Size > 100 || utf8.RuneCountInString(r.Query) > 80 || !utf8.ValidString(r.Query) || strings.ContainsRune(r.Query, 0) {
		return nil, command.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, s.config.Command.Timeout)
	defer cancel()
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		r.Op = "history"
		if e := boxAdmin(ctx, db, r.BoxRequest); e != nil {
			return e
		}
		var event entity.TaskBoxEvent
		if e := db.Take(&event, "id=?", r.ID).Error; e != nil {
			return e
		}
		var now time.Time
		if e := db.Raw("SELECT clock_timestamp()").Scan(&now).Error; e != nil {
			return e
		}
		if r.Completion != "" && (now.Before(event.OpensAt) || r.Completion != "done" && r.Completion != "todo") {
			return command.ErrInvalid
		}
		var e error
		if r.Part == "list" {
			out, e = s.linkedList(ctx, db, r, event, now)
		} else {
			out, e = s.linkedDetail(ctx, db, r, event, now)
		}
		return e
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, boxError(err)
	}
	return out, nil
}

type linkedRow struct {
	ID, OwnerID, IdentityMode, Nickname string
	PublicTitle                         *string
	CreatedAt                           time.Time
}

// 与公开投影相同的当前审核版本、处罚和隐私屏障。在数据库内过滤后批量计算别名，
// 不用真实昵称预筛半匿名心愿，也不加载正文、图片或任务树。
func linkedCandidates(db *gorm.DB, event string, now time.Time) *gorm.DB {
	return db.Table("public.wishes w").
		Select("w.id,w.owner_id,w.identity_mode,w.created_at,v.public_title,CASE WHEN w.identity_mode='semi' THEN '' ELSE a.nickname END AS nickname").
		Joins("JOIN public.accounts a ON a.id=w.owner_id AND a.lifecycle='active'").
		Joins("JOIN public.wish_versions v ON v.wish_id=w.id AND v.content_version=w.current_content_version").
		Joins("JOIN public.content_registry r ON r.entity_id=w.id AND r.kind='wish' AND r.author_id=w.owner_id AND r.content_version=w.current_content_version").
		Joins("JOIN public.moderation_tasks t ON t.id=v.review_task_id AND t.content_id=r.id AND t.content_version=w.current_content_version").
		Where(`w.task_box_event_id=? AND w.state='published' AND w.published_at IS NOT NULL AND w.draft_deleted_at IS NULL AND NOT w.operational_hidden
 AND (a.verification='verified' OR v.verification_waiver_version IS NOT NULL)
 AND v.moderation_status='approved' AND char_length(btrim(v.public_body))>0 AND char_length(v.public_body)<=500 AND r.status='approved'
 AND v.school_detection_state='completed' AND r.school_detection_state='completed'
 AND v.school_detection_version<>'pending' AND v.school_detection_version=r.school_detection_version
 AND v.school_related=r.school_related AND (NOT v.school_related OR t.reviewer_id IS NOT NULL)
 AND t.status='approved' AND t.decision='approved' AND t.subject_epoch=a.auth_epoch AND t.restriction_epoch=w.restriction_epoch
 AND t.hold_epoch=COALESCE((SELECT max(h.hold_epoch) FROM public.privacy_holds h WHERE h.target_kind='wish' AND h.target_id=w.id),0)
 AND NOT EXISTS(SELECT 1 FROM public.privacy_holds h WHERE h.target_kind='wish' AND h.target_id=w.id AND h.status='active')
 AND NOT EXISTS(SELECT 1 FROM public.content_restrictions x JOIN public.content_registry c ON c.id=x.content_id WHERE c.kind='wish' AND c.entity_id=w.id AND x.active)
 AND NOT EXISTS(SELECT 1 FROM public.penalties p WHERE p.account_id=w.owner_id AND p.action_kind IN ('mute','ban')
 AND p.revoked_at IS NULL AND p.starts_at<=? AND (p.ends_at IS NULL OR p.ends_at>?))`, event, now, now).
		Order("w.created_at DESC,w.id")
}

func (s *Service) linkedList(ctx context.Context, db *gorm.DB, r LinkedRequest, event entity.TaskBoxEvent, now time.Time) (boxMap, error) {
	const batchSize = 128
	start, total := (r.Page-1)*r.Size, 0
	page := make([]boxMap, 0, r.Size)
	var pageIDs []string
	var last linkedRow
	for {
		q := linkedCandidates(db, event.ID, now)
		if last.ID != "" {
			q = q.Where("w.created_at<? OR (w.created_at=? AND w.id>?)", last.CreatedAt, last.CreatedAt, last.ID)
		}
		var batch []linkedRow
		if err := q.Limit(batchSize).Scan(&batch).Error; err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		var ids []string
		for _, row := range batch {
			ids = append(ids, row.ID)
		}
		var stats map[string]boxProgress
		if r.Completion != "" {
			var err error
			stats, err = boxProgressFor(ctx, db, ids, "", now)
			if err != nil {
				return nil, err
			}
		}
		for _, row := range batch {
			label := row.Nickname
			if row.IdentityMode == "semi" {
				label = "心愿友" + s.displayID("wish.alias", row.ID, row.OwnerID)
			}
			title := publicTitle(entity.WishVersion{PublicTitle: row.PublicTitle})
			if !strings.Contains(title, r.Query) && !strings.Contains(label, r.Query) {
				continue
			}
			p := stats[row.ID]
			if r.Completion == "done" && p.CompletedCount == 0 || r.Completion == "todo" && p.TaskCount <= p.CompletedCount {
				continue
			}
			if total >= start && len(page) < r.Size {
				pageIDs = append(pageIDs, row.ID)
				page = append(page, boxMap{"wish_id": row.ID, "title": title, "owner_label": label})
			}
			total++
		}
		if len(batch) < batchSize {
			break
		}
		last = batch[len(batch)-1]
	}
	if err := s.linkedCounts(ctx, db, pageIDs, page, event, now, false); err != nil {
		return nil, err
	}
	return boxMap{"event_id": event.ID, "event_name": event.Name, "opens_at": event.OpensAt, "phase": TaskBoxPhase(event, now), "server_time": now, "items": page, "total": total, "page": r.Page, "page_size": r.Size}, nil
}

func (s *Service) linkedCounts(ctx context.Context, db *gorm.DB, ids []string, items []boxMap, event entity.TaskBoxEvent, now time.Time, detail bool) error {
	if len(ids) == 0 {
		return nil
	}
	stats, err := boxProgressFor(ctx, db, ids, "", now)
	if err != nil {
		return err
	}
	cards := make([]PublicContent, len(ids))
	for i, id := range ids {
		items[i]["task_count"] = stats[id].TaskCount
		cards[i].ID = id
		cards[i].TaskBoxOpensAt = &event.OpensAt
	}
	if now.Before(event.OpensAt) {
		return nil
	}
	if err = s.EnrichInteractionStats(ctx, db, cards, "", now); err != nil {
		return err
	}
	for i, c := range cards {
		items[i]["comment_count"] = c.CommentCount
		if detail {
			items[i]["completed_count"] = stats[c.ID].CompletedCount
		}
	}
	return nil
}

func (s *Service) linkedDetail(ctx context.Context, db *gorm.DB, r LinkedRequest, event entity.TaskBoxEvent, now time.Time) (boxMap, error) {
	a, err := s.readBoxWish(ctx, db, r.WishID, "", now)
	if err != nil {
		return nil, err
	}
	if a.event.ID != event.ID {
		return nil, command.ErrNotFound
	}
	if r.Part == "detail" {
		item := boxMap{"event_id": event.ID, "phase": TaskBoxPhase(event, now), "opens_at": event.OpensAt, "wish_id": a.row.ID, "title": publicTitle(a.content), "body": a.content.PublicBody, "version": a.row.Version, "owner_label": s.publicAuthor(ctx, a, a.snapshot.Review.Tags).Nickname}
		return item, s.linkedCounts(ctx, db, []string{a.row.ID}, []boxMap{item}, event, now, true)
	}
	if now.Before(event.OpensAt) {
		return nil, command.ErrNotFound
	}
	if r.Part == "comments" {
		return linkedComments(ctx, db, r, now)
	}
	// 只有尚有同版可见回复的撤回根楼保留定位，不读取它的正文和反馈。
	replies := boxVisible(db, a, "", now).Where("type='reply'")
	roots := boxEligible(db, a, "", now).Where("type='task' AND visible_from<=?", now).
		Where("status='approved' OR (status='withdrawn' AND (id,revision) IN (?))", replies.Session(&gorm.Session{}).Select("parent_id,parent_version"))
	if r.Part == "replies" {
		var root boxRow
		if err = roots.Where("id=?", r.TaskID).Take(&root).Error; err != nil {
			return nil, err
		}
		if root.Version != r.ExpectedVersion {
			return nil, command.ErrVersionConflict
		}
		return s.linkedRows(ctx, db, r, replies.Where("parent_id=? AND parent_version=?", root.ID, root.Revision).Order("created_at,id"), a, now)
	}
	if r.Part != "tasks" {
		return nil, command.ErrInvalid
	}
	return s.linkedRows(ctx, db, r, roots.Order("visible_from DESC,id"), a, now)
}

func (s *Service) linkedRows(ctx context.Context, db *gorm.DB, r LinkedRequest, q *gorm.DB, a aggregate, now time.Time) (boxMap, error) {
	var total int64
	if err := q.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return nil, err
	}
	var rows []boxRow
	if err := q.Offset((r.Page - 1) * r.Size).Limit(r.Size).Find(&rows).Error; err != nil {
		return nil, err
	}
	labels, err := s.boxLabels(ctx, db, rows, now)
	if err != nil {
		return nil, err
	}
	items := make([]boxMap, 0, len(rows))
	var ids []string
	for _, row := range rows {
		var item boxMap
		if row.Status == "withdrawn" {
			item = boxReceipt(row, true)
		} else {
			var err error
			item, err = s.boxLabeledItem(ctx, row, "", labels)
			if err != nil {
				return nil, err
			}
		}
		items = append(items, item)
		ids = append(ids, row.ID)
	}
	if r.Part == "tasks" && len(ids) > 0 {
		// 仅聚合当前页的回复数。长楼的回复正文必须另行翻页授权读取。
		var counts []struct {
			ParentID             string
			ParentVersion, Total int64
		}
		if err := boxVisible(db, a, "", now).Where("type='reply' AND parent_id IN ?", ids).Select("parent_id,parent_version,count(*) AS total").Group("parent_id,parent_version").Scan(&counts).Error; err != nil {
			return nil, err
		}
		var feedback []boxRow
		if err := boxVisible(db, a, "", now).Where("type='feedback' AND parent_id IN ?", ids).Order("created_at DESC,id").Find(&feedback).Error; err != nil {
			return nil, err
		}
		feedbackLabels, err := s.boxLabels(ctx, db, feedback, now)
		if err != nil {
			return nil, err
		}
		for i, row := range rows {
			items[i]["reply_count"] = 0
			for _, c := range counts {
				if c.ParentID == row.ID && c.ParentVersion == row.Revision {
					items[i]["reply_count"] = c.Total
				}
			}
			if row.Status != "approved" {
				continue
			}
			for _, f := range feedback {
				if f.ParentID != nil && *f.ParentID == row.ID && f.ParentVersion == row.Revision {
					item, err := s.boxLabeledItem(ctx, f, "", feedbackLabels)
					if err != nil {
						return nil, err
					}
					items[i]["feedback"] = item
					break
				}
			}
		}
	}
	return boxMap{"page": r.Page, "page_size": r.Size, "total": total, "items": items}, nil
}

func linkedComments(ctx context.Context, db *gorm.DB, r LinkedRequest, now time.Time) (boxMap, error) {
	visible := visibleWishComments(ctx, db, now).Where("c.wish_id=?", r.WishID).
		Select("c.id,c.kind,cv.public_body AS body,c.root_comment_id,c.reply_to_comment_id,'approved'::text AS status,c.published_at")
	// 已撤回根评只在仍有可见回复时提供一个无正文占位。
	q := db.Table(`(WITH visible AS (?) SELECT * FROM visible UNION ALL
 SELECT c.id,c.kind,'' AS body,NULL::uuid,NULL::uuid,c.status,c.published_at
 FROM public.wish_comments c WHERE c.wish_id=? AND c.status='withdrawn'
 AND c.id IN (SELECT root_comment_id FROM visible)) AS discussion`, visible, r.WishID)
	var total int64
	if err := q.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return nil, err
	}
	type comment struct {
		ID               string  `json:"id"`
		Kind             string  `json:"kind"`
		Body             string  `json:"body"`
		Status           string  `json:"status"`
		RootCommentID    *string `json:"root_comment_id"`
		ReplyToCommentID *string `json:"reply_to_comment_id"`
	}
	items := []comment{}
	if err := q.Select("id,kind,body,status,root_comment_id,reply_to_comment_id").Order("published_at,id").Limit(r.Size).Offset((r.Page - 1) * r.Size).Scan(&items).Error; err != nil {
		return nil, err
	}
	return boxMap{"page": r.Page, "page_size": r.Size, "total": total, "items": items}, nil
}
