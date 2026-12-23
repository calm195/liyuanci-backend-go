package app

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"
)

// TestPostgresIndexPlans 仅比较排序和筛选部分。临时表固定分布和时钟，不在业务表试建索引。
func TestPostgresIndexPlans(t *testing.T) {
	f := testBox(t)
	db := f.db.WithContext(t.Context()).Begin()
	defer db.Rollback()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.Error)
	must(db.Exec(`CREATE TEMP TABLE wish_plan ON COMMIT DROP AS
 SELECT gen_random_uuid() AS id,'help' AS category,
 CASE WHEN i%19=0 THEN 'small' ELSE 'large' END AS campus,
 CASE WHEN i%5=0 THEN 'draft' ELSE 'published' END AS state,
 now()-i*interval '1 second' AS published_at,now()+(i%7-1)*interval '1 day' AS expires_at,
 false AS operational_hidden,NULL::timestamp AS draft_deleted_at,NULL::uuid AS task_box_event_id
 FROM generate_series(1,100000) AS i`).Error)
	must(db.Exec("CREATE INDEX plan_existing ON wish_plan(category,campus,published_at DESC,id DESC)").Error)
	must(db.Exec("ANALYZE wish_plan").Error)
	const filter = `draft_deleted_at IS NULL AND NOT operational_hidden AND state='published' AND published_at IS NOT NULL`
	for _, tc := range []struct{ name, columns, extra string }{
		{"default", "published_at DESC,id DESC", ""},
		{"large", "campus,published_at DESC,id DESC", " AND campus='large'"},
		{"small", "campus,published_at DESC,id DESC", " AND campus='small'"},
	} {
		for _, extra := range []bool{false, true} {
			var size int64
			if extra {
				must(db.Exec("CREATE INDEX plan_trial ON wish_plan(" + tc.columns + ") WHERE " + filter).Error)
				must(db.Raw("SELECT pg_relation_size('plan_trial')").Scan(&size).Error)
			}
			for _, deep := range []bool{false, true} {
				where := filter + " AND (expires_at>now() OR task_box_event_id IS NOT NULL)" + tc.extra
				if deep {
					where += " AND (published_at,id)<(now()-interval '12 hour','00000000-0000-0000-0000-000000000000'::uuid)"
				}
				logIndexPlan(t, db, tc.name, deep, size, where)
			}
			// 每轮回滚写入，分别记录新增索引对同形批量写入的影响。
			var samples []time.Duration
			for range 21 {
				must(db.SavePoint("trial_write").Error)
				start := time.Now()
				must(db.Exec(`INSERT INTO wish_plan SELECT gen_random_uuid(),category,campus,state,published_at,expires_at,operational_hidden,draft_deleted_at,task_box_event_id FROM wish_plan LIMIT 100`).Error)
				samples = append(samples, time.Since(start))
				must(db.RollbackTo("trial_write").Error)
			}
			slices.Sort(samples)
			t.Logf("index %s bytes=%d write100_p95=%s", tc.name, size, samples[19])
			if extra {
				must(db.Exec("DROP INDEX pg_temp.plan_trial").Error)
			}
		}
	}
}

func logIndexPlan(t *testing.T, db *gorm.DB, name string, deep bool, size int64, where string) {
	t.Helper()
	var data []byte
	e := db.Raw("EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) SELECT id,published_at FROM wish_plan WHERE " + where + " ORDER BY published_at DESC,id DESC LIMIT 100").Row().Scan(&data)
	if e != nil {
		t.Fatal(e)
	}
	var plans []struct {
		Plan struct {
			Rows      float64 `json:"Actual Rows"`
			LocalHit  int     `json:"Local Hit Blocks"`
			LocalRead int     `json:"Local Read Blocks"`
			Spill     int     `json:"Temp Written Blocks"`
		}
		Millis float64 `json:"Execution Time"`
	}
	if e := json.Unmarshal(data, &plans); e != nil || len(plans) != 1 || plans[0].Plan.Rows != 100 {
		t.Fatal("索引试验返回不足", e)
	}
	p := plans[0]
	t.Logf("index %s deep=%t bytes=%d rows=%.0f blocks=%d spill=%d ms=%.3f", name, deep, size, p.Plan.Rows, p.Plan.LocalHit+p.Plan.LocalRead, p.Plan.Spill, p.Millis)
}
