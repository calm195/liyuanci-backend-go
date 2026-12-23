package moderation

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/contentreview"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

// CaseQuery 仅筛选已有授权范围内的普通审核元数据，不批量解密正文。
type CaseQuery struct {
	taskBox   bool
	CountOnly bool
	Q         string
	Status    string
	Kind      string
	Cursor    string
	Limit     int
	Page      int
}

func normalizeCaseQuery(q CaseQuery) (CaseQuery, error) {
	q.Q = strings.TrimSpace(q.Q)
	if q.Status == "" {
		q.Status = "human_required"
	}
	if q.CountOnly {
		if q.Status != "human_required" || q.Cursor != "" || q.Page > 1 {
			return q, command.ErrInvalid
		}
		if q.Page == 0 {
			q.Page = 1
		}
	}
	if q.Limit == 0 {
		q.Limit = 20
	}
	if q.Status == "processing" && !slices.Contains([]string{"wish", "wish_comment", "task_box_wish", "task_box_comment"}, q.Kind) {
		return q, command.ErrInvalid
	}
	if !utf8.ValidString(q.Q) || utf8.RuneCountInString(q.Q) > 80 || strings.ContainsRune(q.Q, 0) ||
		!slices.Contains([]string{"human_required", "all", "approved", "rejected", "processing", "processed"}, q.Status) ||
		!slices.Contains([]string{"", "wish", "wish_comment", "application", "message", "story", "task_box_wish", "task_box_comment"}, q.Kind) || q.Limit < 1 || q.Limit > 100 || q.Page < 0 || q.Page > 1000000 || q.Page > 0 && q.Cursor != "" {
		return q, command.ErrInvalid
	}
	return q, nil
}

func caseRank(status string) int {
	if status == "human_required" {
		return 0
	}
	return 1
}

func (s *Service) casePurpose(q CaseQuery) string {
	prefix := "cases.v2:"
	if q.taskBox {
		prefix += "task-box:"
	}
	return prefix + s.digest(struct{ Q, Status, Kind string }{q.Q, q.Status, q.Kind})
}

func (s *Service) caseAfter(actor string, q CaseQuery) (id string, rank int, err error) {
	if q.Cursor == "" {
		return "", 0, nil
	}
	// 排序组写入签名用途而非重新查询锚点状态，避免案件审核后游标跳组。
	for group, suffix := range []string{":0", ":1"} {
		if id, err = s.after(actor, s.casePurpose(q)+suffix, q.Cursor); err == nil {
			return id, group, nil
		}
	}
	return "", 0, command.ErrInvalid
}

// QueryCases 在SQL分页前应用授权、编号搜索、状态和类型筛选，再按需审核优先排序。
func (s *Service) QueryCases(ctx context.Context, token, rid string, input CaseQuery) (out Page, err error) {
	defer func() {
		if err != nil {
			out = Page{}
		}
	}()
	defer s.done("cases.list", rid, time.Now(), &err)
	input, err = normalizeCaseQuery(input)
	if err != nil {
		return
	}
	input.taskBox = wish.TaskBoxSupported(ctx)
	if !input.taskBox && (input.Kind == "task_box_wish" || input.Kind == "task_box_comment") {
		return out, command.ErrClientUpgradeRequired
	}
	out.Items = []Summary{}
	err = s.transaction(ctx, func(db *gorm.DB) error {
		actor, e := s.authorize(db.Statement.Context, db, token, command.Discovery{})
		if e != nil {
			return e
		}
		after, rank, e := s.caseAfter(actor, input)
		if e != nil {
			return e
		}
		q := caseScope(db, input)
		if input.Q != "" {
			// 只搜索现有可见元数据编号；未知正文关键词自然无结果，不触发敏感内容解密。
			q = q.Where("strpos(lower(t.id::text),lower(?))>0 OR strpos(lower(c.id::text),lower(?))>0 OR strpos(lower(c.entity_id::text),lower(?))>0", input.Q, input.Q, input.Q)
		}
		const priority = "CASE WHEN t.status='human_required' THEN 0 ELSE 1 END"
		if after != "" {
			q = q.Where("("+priority+">?) OR ("+priority+"=? AND t.id>?)", rank, rank, after)
		}
		var rows []Summary
		now := time.Now()
		bounded, paging, delayed, e := casePage(q, input, now)
		out.DelayedTotal = delayed
		if e != nil {
			return e
		}
		out.PageNumber = paging
		// 仅查待办数的页签不读取也不返回案件明细。
		if input.CountOnly {
			return nil
		}
		if e = bounded.Order(priority + ",t.id").Scan(&rows).Error; e != nil {
			return e
		}
		if len(rows) > input.Limit {
			rows = rows[:input.Limit]
			last := rows[len(rows)-1]
			suffix := ":0"
			if caseRank(last.Status) == 1 {
				suffix = ":1"
			}
			next := s.cursor(actor, s.casePurpose(input)+suffix, last.ID)
			out.NextCursor = &next
		}
		if input.Status == "processing" {
			for i := range rows {
				row := &rows[i]
				row.ReviewStage = contentreview.Progress(row.Status, row.CreatedAt, now, row.ReviewStage == "media_pending", row.ReviewStage == "attention")
				if row.ReviewStage == "delayed" {
					row.Status = "delayed"
				}
			}
		}
		out.Items = rows
		if out.Items == nil {
			out.Items = []Summary{}
		}
		return nil
	})
	return
}

const caseAttention = "EXISTS(SELECT 1 FROM public.work_items wi WHERE wi.kind='wish_review' AND wi.target_id=t.id AND wi.status='attention')"

// casePage 在统计处理队列总量时同步计算延迟总量，二者共用授权、筛选与时间边界。
func casePage(q *gorm.DB, input CaseQuery, now time.Time) (*gorm.DB, command.PageNumber, *int64, error) {
	if input.Status != "processing" || input.Page == 0 {
		page, meta, err := command.NumberedPage(q, input.Page, input.Limit)
		return page, meta, nil, err
	}
	var counts struct{ Total, Delayed int64 }
	err := q.Session(&gorm.Session{}).Select("count(*) AS total,count(*) FILTER(WHERE t.created_at<=? OR "+caseAttention+") AS delayed", now.Add(-contentreview.DelayThreshold)).Scan(&counts).Error
	if err != nil {
		return nil, command.PageNumber{}, nil, err
	}
	meta := command.PageAt(counts.Total, input.Page, input.Limit)
	return q.Offset((meta.Page - 1) * input.Limit).Limit(input.Limit), meta, &counts.Delayed, nil
}

// caseScope 必须先确定归属再分页。普通审核即使不指定类型，也不会包含任务盒记录。
func caseScope(db *gorm.DB, input CaseQuery) *gorm.DB {
	const fields = "t.id,t.version,t.status,t.created_at,c.kind,t.content_version,box.task_box_event_id,ev.name AS event_name"
	q := db.Model(&entity.ModerationTask{}).Table("public.moderation_tasks AS t").
		Select(fields).
		Joins("JOIN public.content_registry c ON c.id=t.content_id AND c.kind IN ('wish','wish_comment','application','message','story')").
		Joins("LEFT JOIN public.wish_comments wc ON c.kind='wish_comment' AND wc.id=c.entity_id").
		Joins("LEFT JOIN public.wishes box ON box.id=CASE WHEN c.kind='wish' THEN c.entity_id ELSE wc.wish_id END").
		Joins("LEFT JOIN public.task_box_events ev ON ev.id=box.task_box_event_id").
		Joins("JOIN public.accounts a ON a.id=c.author_id AND a.lifecycle='active'").
		Where("NOT EXISTS(SELECT 1 FROM public.content_restrictions r WHERE r.content_id=c.id AND r.kind='crisis' AND r.active)").
		Where("t.subject_epoch=a.auth_epoch AND t.content_version=c.content_version")
	// 与详情的当前绑定、隐私代次和讨论有效期保持一致，避免出现无法调阅的案件或虚高的待办数。
	q = q.Where(`c.kind NOT IN ('wish','wish_comment') OR (
		box.draft_deleted_at IS NULL
		AND NOT EXISTS(SELECT 1 FROM public.privacy_holds h WHERE h.target_kind='wish' AND h.target_id=box.id
			AND (h.hold_epoch>t.hold_epoch OR (h.status='active' AND NOT (t.privacy_recheck AND h.required_content_version<=t.content_version))))
		AND (
			(c.kind='wish' AND box.owner_id=c.author_id
				AND (box.current_content_version=c.content_version OR box.revision_content_version=c.content_version)
				AND EXISTS(SELECT 1 FROM public.wish_versions v
					WHERE v.wish_id=box.id AND v.content_version=c.content_version AND v.review_task_id=t.id))
			OR (c.kind='wish_comment' AND wc.author_id=c.author_id AND wc.content_version=c.content_version
				AND wc.status NOT IN ('withdrawn','cancelled') AND wc.comments_epoch=box.comments_epoch
				AND wc.parent_content_version=box.current_content_version AND box.state='published' AND box.comments_open
				AND t.restriction_epoch=box.restriction_epoch
				AND ((box.task_box_event_id IS NULL AND box.expires_at>now()) OR ev.opens_at<=now())
				AND EXISTS(SELECT 1 FROM public.wish_comment_versions cv WHERE cv.comment_id=wc.id
					AND cv.content_version=c.content_version AND cv.content_registry_id=c.id AND cv.review_task_id=t.id)
				AND NOT EXISTS(SELECT 1 FROM public.privacy_holds h WHERE h.target_kind='wish_comment' AND h.target_id=wc.id AND h.status='active'))
		)
	)`)
	switch input.Kind {
	case "task_box_wish":
		q = q.Where("c.kind='wish' AND box.task_box_event_id IS NOT NULL")
	case "task_box_comment":
		q = q.Where("c.kind='wish_comment' AND box.task_box_event_id IS NOT NULL")
	default:
		q = q.Where("box.task_box_event_id IS NULL")
		if input.Kind != "" {
			q = q.Where("c.kind=?", input.Kind)
		}
	}
	if input.Status == "processing" {
		// 未扫描记录只投影进度，不能通过普通案件详情或决定接口调阅与放行。
		return q.Select(fields + `,CASE
            WHEN ` + caseAttention + ` THEN 'attention'
            WHEN c.kind='wish' AND EXISTS(
                SELECT 1 FROM public.wish_version_images vi JOIN public.wish_images i ON i.id=vi.image_id
                WHERE vi.wish_id=box.id AND vi.content_version=t.content_version AND i.scan_state='pending'
            ) THEN 'media_pending' ELSE '' END AS review_stage`).
			Where("t.status='pending' AND NOT t.privacy_recheck AND NOT t.crisis_recheck AND NOT box.operational_hidden").
			Where("t.restriction_epoch=box.restriction_epoch").
			Where("(c.kind='wish' AND coalesce(box.revision_content_version,box.current_content_version)=c.content_version) OR (c.kind='wish_comment' AND wc.status IN ('pending_scan','pending_review'))")
	}
	q = q.Joins("JOIN public.moderation_scans s ON s.task_id=t.id").
		Where("NOT s.crisis_hit AND (s.ordinary_hit OR (c.kind<>'message' AND s.school_related))").
		Where("t.status IN ?", []string{"human_required", "approved", "rejected"})
	switch input.Status {
	case "processed":
		return q.Where("t.status IN ?", []string{"approved", "rejected"})
	case "all":
		return q
	default:
		return q.Where("t.status=?", input.Status)
	}
}
