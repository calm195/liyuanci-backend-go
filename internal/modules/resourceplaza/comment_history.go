package resourceplaza

import (
	"context"
	"errors"
	"slices"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// HistoryTarget 仅含原对象及定位所需的公开标识。
type HistoryTarget struct {
	ID             string  `json:"id"`
	Title          string  `json:"title"`
	RootID         *string `json:"root_id,omitempty"`
	ReplyToID      *string `json:"reply_to_id,omitempty"`
	ContentVersion int64   `json:"content_version,omitempty"`
	OfferingID     string  `json:"offering_id,omitempty"`
	TeacherName    string  `json:"teacher_name,omitempty"`
	CollegeName    string  `json:"college_name,omitempty"`
}

// HistoryItem 不携带作者引用、身份快照、运营备注或未公开的原帖正文。
type HistoryItem struct {
	Source         string         `json:"source"`
	ID             string         `json:"id"`
	Kind           string         `json:"kind"`
	SubmittedAt    time.Time      `json:"submitted_at"`
	Version        int64          `json:"version"`
	Status         string         `json:"status"`
	Body           string         `json:"body"`
	Reason         string         `json:"reason"`
	Target         *HistoryTarget `json:"target"`
	AllowedActions []string       `json:"allowed_actions"`
	rank           int
}

// HistoryViewer 复用本次查询已核验的主体、处罚和数据库时间，避免逐条重查禁言状态。
type HistoryViewer struct {
	ID    string
	Now   time.Time
	Muted bool
}

// HistoryProjector 由各域在同一连接内重验本人权限并投影当前版本。
type HistoryProjector func(context.Context, *gorm.DB, HistoryViewer, string) (HistoryItem, error)

type historyPage struct {
	Items   []HistoryItem     `json:"items"`
	Next    *string           `json:"next_cursor"`
	Sources map[string]string `json:"sources"`
}

type historySource struct{ name, table, stamp string }

var historySources = []historySource{
	{"wish", "public.wish_comments", "created_at"},
	{"whisper", "public.whisper_comments", "created_at"},
	{"guide", "public.community_guide_comments", "submitted_at"},
	{"course", "public.learning_course_comments", "created_at"},
	{"offering", "public.learning_offering_comments", "created_at"},
}

// CommentHistory 固定来源序号与首屏截止时间。缺失源直至下次刷新都不回填，以免跳过记录。
func (s *Service) CommentHistory(ctx context.Context, token, rid string, q Query, readers map[string]HistoryProjector) (out any, err error) {
	defer s.done("comment.history", rid, time.Now(), &err)
	if q.Limit < 1 || q.Limit > 50 || q.Scope != "all" && !slices.ContainsFunc(historySources, func(v historySource) bool { return q.Scope == v.name }) {
		return nil, command.ErrInvalid
	}
	ctx = command.WithCommentExperience(ctx)
	err = s.authorize(ctx, token, false, false, false, false, true, func(db *gorm.DB, a actor) error {
		q.entryVersion = a.Epoch
		point, e := s.after(a, "comment.history", q)
		if e != nil {
			return e
		}
		if point.ID == "" {
			point.Cutoff = &a.Now
		}
		if point.Cutoff == nil {
			return command.ErrInvalid
		}
		page := historyPage{Items: []HistoryItem{}, Sources: map[string]string{}}
		failed, ok := 0, 0
		for i, src := range historySources {
			if q.Scope != "all" && q.Scope != src.name {
				continue
			}
			state := point.Sources[src.name]
			read := readers[src.name]
			switch src.name {
			case "course":
				read = s.CourseComments().learningHistory
			case "offering":
				read = s.learningHistory
			}
			switch {
			case read == nil:
				state = "disabled"
			case i >= 3 && !a.Verified:
				state = "forbidden"
			case state == "" || state == "ok":
				if e = db.SavePoint("history_source").Error; e != nil {
					return e
				}
				items, readErr := src.read(ctx, db, a, point, i+1, q.Limit, read)
				if readErr != nil {
					if e = db.RollbackTo("history_source").Error; e != nil {
						return e
					}
					state = "unavailable"
					if errors.Is(readErr, command.ErrForbidden) || errors.Is(readErr, command.ErrVerificationRequired) {
						state = "forbidden"
					}
				} else {
					state = "ok"
					page.Items = append(page.Items, items...)
				}
				if e = db.Exec("RELEASE SAVEPOINT history_source").Error; e != nil {
					return e
				}
			}
			page.Sources[src.name] = state
			if state == "ok" {
				ok++
			}
			if state == "unavailable" {
				failed++
			}
		}
		if failed > 0 && ok == 0 {
			return command.ErrUnavailable
		}
		sort.Slice(page.Items, func(i, j int) bool {
			l, r := page.Items[i], page.Items[j]
			if !l.SubmittedAt.Equal(r.SubmittedAt) {
				return l.SubmittedAt.After(r.SubmittedAt)
			}
			if l.rank != r.rank {
				return l.rank > r.rank
			}
			return l.ID > r.ID
		})
		if len(page.Items) > q.Limit {
			page.Items = page.Items[:q.Limit]
			last := page.Items[q.Limit-1]
			page.Next, e = s.next(a, "comment.history", q, cursor{At: last.SubmittedAt, ID: last.ID, Sort: last.rank, Cutoff: point.Cutoff, Sources: page.Sources})
		}
		out = page
		return e
	})
	return out, err
}

func (src historySource) read(ctx context.Context, db *gorm.DB, a actor, point cursor, rank, limit int, read HistoryProjector) ([]HistoryItem, error) {
	var keys []struct {
		ID string
		At time.Time
	}
	query := db.Table(src.table+" AS h").Select("h.id,h."+src.stamp+" AS at").Where("h.author_id=? AND h."+src.stamp+"<=?", a.ID, *point.Cutoff)
	switch src.name {
	case "course":
		query = query.Where("EXISTS(SELECT 1 FROM public.learning_courses c WHERE c.id=h.course_id AND c.enabled)")
	case "offering":
		query = query.Where("EXISTS(SELECT 1" + offeringJoins + " WHERE o.id=h.offering_id AND " + activeOffering + ")")
	}
	if point.ID != "" {
		query = query.Where("(h."+src.stamp+",?::int,h.id)<(?,?,?::uuid)", rank, point.At, point.Sort, point.ID)
	}
	if e := query.Order("h." + src.stamp + " DESC,h.id DESC").Limit(limit + 1).Scan(&keys).Error; e != nil {
		return nil, e
	}
	items := make([]HistoryItem, 0, len(keys))
	viewer := HistoryViewer{ID: a.ID, Now: a.Now, Muted: a.Muted}
	for _, key := range keys {
		r, e := read(ctx, db, viewer, key.ID)
		if e != nil {
			return nil, e
		}
		r.ID, r.Source, r.SubmittedAt, r.rank = key.ID, src.name, key.At, rank
		if r.Kind == "" {
			r.Kind = "comment"
		}
		if r.AllowedActions == nil {
			r.AllowedActions = []string{}
		}
		items = append(items, r)
	}
	return items, nil
}

func (s *Service) learningHistory(_ context.Context, db *gorm.DB, viewer HistoryViewer, id string) (HistoryItem, error) {
	var row commentRecord
	var r HistoryItem
	if e := s.commentRows(db).Where("id=? AND author_id=?", id, viewer.ID).Take(&row).Error; e != nil {
		return r, e
	}
	receipt, e := s.commentReceipt(db, row)
	if e != nil {
		return r, e
	}
	r.Status, r.Body, r.Version, r.Reason = receipt.Status, receipt.Body, receipt.Version, receipt.Reason
	if r.Status == "withdrawn" || r.Status == "removed" {
		return r, nil
	}
	target := &HistoryTarget{}
	if s.courseComments {
		e = db.Raw("SELECT id,name AS title FROM public.learning_courses WHERE id=? AND enabled", row.CourseID).Take(target).Error
	} else {
		e = db.Raw("SELECT c.id,c.name AS title,o.id AS offering_id,t.name AS teacher_name,k.name AS college_name"+offeringJoins+" WHERE o.id=? AND "+activeOffering, row.OfferingID).Take(target).Error
	}
	if e != nil {
		return r, e
	}
	r.Target = target
	if r.Status == "published" {
		r.AllowedActions = append(r.AllowedActions, "locate")
	}
	if r.Status == "pending" || r.Status == "published" {
		r.AllowedActions = append(r.AllowedActions, "withdraw")
	}
	if r.Status == "rejected" && !viewer.Muted {
		var active int64
		if e = s.commentRows(db).Where(s.subjectColumn()+"=? AND author_id=? AND status IN ('pending','published')", row.subjectID(), viewer.ID).Count(&active).Error; e != nil {
			return r, e
		}
		if active == 0 {
			r.AllowedActions = []string{"resubmit"}
		}
	}
	return r, nil
}
