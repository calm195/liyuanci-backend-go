package app

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
)

// 普通审核与任务盒复用真实的领取范围，未来任务不计入到期等待。
type queueSample struct {
	Kind                                    string
	Due, Attention, Future, Leased, Expired int64
	Waiting                                 int64
	Oldest, Age                             float64
}

func readQueues(ctx context.Context, db *gorm.DB) ([]queueSample, error) {
	var rows []queueSample
	err := db.WithContext(ctx).Raw(`WITH jobs AS (
 SELECT w.kind,CASE WHEN w.kind='whisper_capsule_unlock' AND (`+whisper.CapsuleReady+`)
 THEN 'pending' ELSE w.status END AS status,
 CASE WHEN w.kind='whisper_capsule_unlock' AND w.status='waiting' THEN greatest(w.next_at,c.unlock_at)
 ELSE w.next_at END AS next_at,w.lease_until,w.created_at FROM public.work_items w
 LEFT JOIN public.whisper_capsules c ON w.kind='whisper_capsule_unlock' AND c.id=w.target_id
 WHERE w.status IN ('pending','retry_wait','attention','leased','waiting')
 AND (w.status='attention' OR (
 (w.kind<>'student_card.scan' OR w.target_kind='asset')
 AND (w.kind NOT IN ('whisper_review','whisper_capsule_unlock','matchmaking_auto_pairing') OR EXISTS (
 SELECT 1 FROM public.outbox_events ev WHERE ev.work_id=w.id AND ev.superseded_at IS NULL
 AND (w.kind<>'matchmaking_auto_pairing' OR w.target_kind='matchmaking_auto_job' AND ev.event_type='matchmaking.auto_requested')
 ))
 ))
 AND (w.kind<>'wish_review' OR w.status='attention' OR w.id IN (
 SELECT w.id `+moderation.ReviewCandidates+` AND w.status IN ('pending','retry_wait','leased')))
 UNION ALL SELECT CASE WHEN c.content_type LIKE 'whisper_%' THEN 'whisper_care' ELSE 'content_care' END,
 d.status,d.next_at,d.lease_until,c.detected_at
 FROM evidence.crisis_deliveries d JOIN evidence.crisis_cases c ON c.id=d.case_id
 WHERE d.kind='care' AND d.status IN ('pending','leased')
 UNION ALL SELECT 'delete_'||scope||'_'||phase,'pending',next_at,NULL,created_at FROM public.deletion_jobs WHERE phase<>'completed'
 UNION ALL SELECT 'box_screen',CASE WHEN b.screen_attention THEN 'attention' ELSE 'pending' END,coalesce(b.screen_next_at,b.created_at),NULL,b.created_at `+moderation.BoxCandidates+`
 UNION ALL SELECT 'box_notice','pending',e.visible_from,NULL,e.created_at `+contentquery.TaskBoxRootScope+` AND e.status='approved' AND e.notified_at IS NULL
 UNION ALL SELECT 'review_manual','waiting',created_at,NULL,created_at FROM public.moderation_tasks WHERE status='human_required'
 UNION ALL SELECT 'box_'||b.screening,'waiting',b.created_at,NULL,b.created_at FROM public.task_box_entries b
 WHERE b.status='pending' AND (b.screening='clear' OR (b.screening='isolated' AND NOT EXISTS (
 SELECT 1 FROM evidence.crisis_cases x WHERE x.content_type='task_box_'||b.type
 AND x.source_entity_id=b.id AND x.source_content_version=b.revision AND x.status IN ('resolved','false_positive'))))
 ), classified AS (
 SELECT *, (status IN ('pending','retry_wait') OR status='leased' AND lease_until<=statement_timestamp())
 AND next_at<=statement_timestamp() AS ready FROM jobs
 )
 SELECT kind,count(*) FILTER(WHERE ready) AS due,
 count(*) FILTER(WHERE status='attention') AS attention,
 count(*) FILTER(WHERE status='waiting') AS waiting,
 coalesce(extract(epoch FROM statement_timestamp()-min(created_at) FILTER(WHERE ready)),0) AS age,
 count(*) FILTER(WHERE next_at>statement_timestamp() AND status IN ('pending','retry_wait')) AS future,
 count(*) FILTER(WHERE status='leased' AND lease_until>statement_timestamp()) AS leased,
 count(*) FILTER(WHERE status='leased' AND lease_until<=statement_timestamp()) AS expired,
 coalesce(extract(epoch FROM statement_timestamp()-min(greatest(next_at,lease_until)) FILTER(WHERE ready)),0) AS oldest
 FROM classified GROUP BY kind`, "wish_review", "moderation_task", "wish.review_requested").Scan(&rows).Error
	return rows, err
}

// 路径和系统错误均不写入采样，缺失、无法读取和未配置分别标识。
func journalStatus(path string) (int64, string) {
	if path == "" {
		return -1, "disabled"
	}
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return -1, "missing"
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return -1, "unavailable"
	}
	return info.Size(), "present"
}

// 首个样本以进程启动为基准，后续只报告与上次采样之间新增的连接等待。
func samplePool(db *gorm.DB, log *zap.Logger, role, journal string, previous sql.DBStats) sql.DBStats {
	pool, err := db.DB()
	if err != nil {
		log.Warn("连接池采集失败", zap.String("event", "pool_error"), zap.String("service", role))
		return previous
	}
	st := pool.Stats()
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	size, state := journalStatus(journal)
	log.Info("进程运行采样",
		zap.String("event", "process_stats"), zap.String("service", role), zap.Int("pid", os.Getpid()),
		zap.Int("max_open", st.MaxOpenConnections), zap.Int("open", st.OpenConnections),
		zap.Int("idle", st.Idle), zap.Int("in_use", st.InUse),
		zap.Int64("wait_count", st.WaitCount-previous.WaitCount),
		zap.Int64("wait_us", (st.WaitDuration-previous.WaitDuration).Microseconds()),
		zap.Any("host", sampleHost(journal)), zap.Int("goroutines", runtime.NumGoroutine()),
		zap.Uint64("heap_bytes", mem.HeapAlloc), zap.Uint32("gc_total", mem.NumGC),
		zap.Int64("journal_bytes", size), zap.String("journal_state", state),
	)
	return st
}

// 只有指定的内容实例采集队列，采集失败不能伪装成空队列。
func sampleQueues(ctx context.Context, db *gorm.DB, log *zap.Logger) {
	bounded, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	rows, err := readQueues(bounded, db)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		log.Warn("任务队列采集失败", zap.String("event", "queue_error"))
		return
	}
	log.Info("任务队列采样", zap.String("event", "queue_stats"), zap.Any("queues", rows))
}

// startTelemetry 保证在宿主释放连接池之前取消并等待采样返回。
func startTelemetry(ctx context.Context, db *gorm.DB, log *zap.Logger, role, journal string, queues bool) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		var prev sql.DBStats
		for i := 0; ctx.Err() == nil; i++ {
			if i%2 == 0 {
				prev = samplePool(db, log, role, journal, prev)
			}
			if role == "account" && journal != "" && i%240 == 0 {
				sampleManifests(ctx, log, journal)
			}
			if queues {
				sampleQueues(ctx, db, log)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// sampleManifests 仅账号进程每小时统计同一账本的对象清单，不记录文件路径。
func sampleManifests(ctx context.Context, log *zap.Logger, path string) {
	dir, err := os.Open(filepath.Dir(path))
	if err == nil {
		defer dir.Close()
		var count, size int64
		for ctx.Err() == nil {
			entries, e := dir.ReadDir(128)
			for _, item := range entries {
				if !strings.HasPrefix(item.Name(), filepath.Base(path)+".") || !strings.HasSuffix(item.Name(), ".objects") {
					continue
				}
				info, failure := item.Info()
				if failure != nil || !info.Mode().IsRegular() {
					log.Warn("删除清单采集失败", zap.String("event", "manifest_error"))
					return
				}
				count++
				size += info.Size()
			}
			if e == io.EOF {
				log.Info("删除清单采集完成", zap.String("event", "manifest_stats"), zap.Int64("count", count), zap.Int64("bytes", size))
				return
			}
			if e != nil {
				break
			}
		}
	}
	if ctx.Err() == nil {
		log.Warn("删除清单采集失败", zap.String("event", "manifest_error"))
	}
}
