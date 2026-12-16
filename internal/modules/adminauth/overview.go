package adminauth

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// Overview 在同一统计时刻返回当前留存及各期新增。
type Overview struct {
	Range       string          `json:"range"`
	GeneratedAt time.Time       `json:"generated_at"`
	Summary     OverviewSummary `json:"summary"`
	Series      []OverviewPoint `json:"series"`
}

// OverviewSummary 的当日以北京时间零点为界，与图表周期无关。
type OverviewSummary struct {
	RegisteredUsers      int64 `json:"registered_users"`
	VerifiedUsers        int64 `json:"verified_users"`
	TodayRegisteredUsers int64 `json:"today_registered_users"`
	TodayVerifiedUsers   int64 `json:"today_verified_users"`
	Wishes               int64 `json:"wishes"`
	Whispers             int64 `json:"whispers"`
	Guides               int64 `json:"guides"`
	Resources            int64 `json:"resources"`
}

// OverviewPoint 只计当前仍留存且首次发生在该期的对象。
type OverviewPoint struct {
	Date               string `json:"date"`
	NewRegisteredUsers int64  `json:"new_registered_users"`
	FirstVerifiedUsers int64  `json:"first_verified_users"`
	NewWishes          int64  `json:"new_wishes"`
	NewWhispers        int64  `json:"new_whispers"`
	NewGuides          int64  `json:"new_guides"`
	NewResources       int64  `json:"new_resources"`
}

// ReadOverview 复核后台会话后读取聚合统计，不授予明细权限。
func (s *Service) ReadOverview(ctx context.Context, token, rid, period string) (out Overview, err error) {
	start := time.Now()
	defer func() {
		if recover() != nil {
			err = command.ErrInternal
		}
		err = normalize(err)
		if err != nil {
			out = Overview{}
		}
		s.complete("dashboard.overview", rid, start, err)
	}()
	if period != "month" && period != "year" {
		return out, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, s.config.Command.Timeout)
	defer cancel()
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if e := s.lockTimeout(ctx, db); e != nil {
			return e
		}
		_, now, e := s.authorized(ctx, db, token)
		if e != nil {
			return e
		}
		out, e = scanOverview(db, now, period, overviewSQL)
		return e
	})
	return
}

func scanOverview(db *gorm.DB, now time.Time, period, query string) (Overview, error) {
	out := Overview{Range: period, GeneratedAt: now}
	var rows []struct {
		Date string
		OverviewSummary
	}
	if err := db.Raw(query, now, period).Scan(&rows).Error; err != nil {
		return Overview{}, err
	}
	for _, r := range rows {
		if r.Date == "summary" {
			out.Summary = r.OverviewSummary
			continue
		}
		out.Series = append(out.Series, OverviewPoint{
			Date: r.Date, NewRegisteredUsers: r.RegisteredUsers, FirstVerifiedUsers: r.VerifiedUsers,
			NewWishes: r.Wishes, NewWhispers: r.Whispers, NewGuides: r.Guides, NewResources: r.Resources,
		})
	}
	return out, nil
}

// 首次认证先在所有通过记录上去重。统计期前的事件只进入总量，避免按日反复扫描。
const overviewSQL = `
WITH params AS (SELECT ?::timestamptz AS cutoff, ?::text AS period),
bounds AS (
 SELECT cutoff, date_trunc('day', cutoff AT TIME ZONE 'Asia/Shanghai') AS today,
 CASE WHEN period='year' THEN 'month' ELSE 'day' END AS unit,
 CASE WHEN period='year' THEN interval '11 months' ELSE interval '29 days' END AS span
 FROM params
), students AS (
 SELECT id,created_at,verification FROM public.accounts, bounds
 WHERE lifecycle='active' AND created_at<cutoff
), events(kind,at_time) AS (
 SELECT 'registered',created_at FROM students
 UNION ALL SELECT 'verified',min(r.reviewed_at) FROM students a
 JOIN public.identity_reviews r ON r.account_id=a.id AND r.status='approved'
 WHERE a.verification='verified' GROUP BY a.id
 UNION ALL SELECT 'wish',w.first_published_at FROM public.wishes w JOIN students a ON a.id=w.owner_id
 WHERE w.draft_deleted_at IS NULL AND NOT EXISTS (
 SELECT 1 FROM public.privacy_holds h WHERE h.target_kind='wish' AND h.target_id=w.id AND h.status='active')
 UNION ALL SELECT 'whisper',w.first_published_at FROM public.whisper_posts w JOIN students a ON a.id=w.owner_id
 WHERE NOT EXISTS (
 SELECT 1 FROM public.privacy_holds h WHERE h.target_kind='whisper_post' AND h.target_id=w.id AND h.status='active')
 UNION ALL SELECT 'guide',g.first_published_at FROM public.community_guides g JOIN students a ON a.id=g.owner_id
 WHERE NOT EXISTS (
 SELECT 1 FROM public.privacy_holds h WHERE h.target_kind='guide' AND h.target_id=g.id AND h.status='active')
 UNION ALL SELECT 'resource',first_published_at FROM public.resource_materials WHERE NOT privacy_blocked
), eligible AS (
 SELECT kind, at_time AT TIME ZONE 'Asia/Shanghai' >= today AS is_today,
 date_trunc(unit,at_time AT TIME ZONE 'Asia/Shanghai') AS bucket FROM events,bounds
 WHERE at_time<cutoff
), counts AS (
 SELECT bucket, count(*) FILTER(WHERE kind='registered') AS registered_users,
 count(*) FILTER(WHERE kind='verified') AS verified_users,
 count(*) FILTER(WHERE kind='registered' AND is_today) AS today_registered_users,
 count(*) FILTER(WHERE kind='verified' AND is_today) AS today_verified_users,
 count(*) FILTER(WHERE kind='wish') AS wishes, count(*) FILTER(WHERE kind='whisper') AS whispers,
 count(*) FILTER(WHERE kind='guide') AS guides, count(*) FILTER(WHERE kind='resource') AS resources
 FROM eligible GROUP BY GROUPING SETS ((bucket),())
), dates AS (
 SELECT generate_series(date_trunc(unit,today)-span,date_trunc(unit,today),('1 '||unit)::interval) AS stamp FROM bounds
 UNION ALL SELECT NULL
)
SELECT coalesce(to_char(stamp,'YYYY-MM-DD'),'summary') AS date,
 coalesce(registered_users,0) AS registered_users,
 CASE WHEN stamp IS NULL THEN (SELECT count(*) FROM students WHERE verification='verified')
 ELSE coalesce(verified_users,0) END AS verified_users,
 coalesce(today_registered_users,0) AS today_registered_users,coalesce(today_verified_users,0) AS today_verified_users,
 coalesce(wishes,0) AS wishes,coalesce(whispers,0) AS whispers,coalesce(guides,0) AS guides,coalesce(resources,0) AS resources
FROM dates LEFT JOIN counts ON bucket IS NOT DISTINCT FROM stamp ORDER BY stamp NULLS LAST`
