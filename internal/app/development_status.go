package app

import (
	"context"
	"database/sql"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/config"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform"
)

// DevelopmentStatus 仅供本机开发启动与巡检，不导出任务编号、正文或数据库凭据。
type DevelopmentStatus struct {
	Database   string
	Enabled    int
	Collecting int
	LastScan   *time.Time
	Queue      []DevelopmentQueue `gorm:"-"`
}

type DevelopmentQueue struct {
	Kind      string
	Waiting   int
	Oldest    int64
	Attention int
}

// ReadDevelopmentStatus 只连接开发库。优先报告同一批消费可能推进的全部持久任务。
func ReadDevelopmentStatus(ctx context.Context, path string) (out DevelopmentStatus, err error) {
	cfg, err := config.Load(path)
	if err != nil || cfg.Environment != "development" || (cfg.Mode != "development" && cfg.Mode != "business") {
		return out, command.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	d := cfg.Database
	db, closePool, err := platform.OpenRuntimeDatabaseWithLimits(ctx, d.DSN, zap.NewNop(), 1, 0, d.MaxLifetime)
	if err != nil {
		return out, err
	}
	defer func() {
		if e := closePool(); err == nil {
			err = e
		}
	}()
	return developmentStatus(ctx, db, d.Name)
}

func developmentStatus(ctx context.Context, db *gorm.DB, name string) (out DevelopmentStatus, err error) {
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := tx.Raw(`SELECT current_database() AS database,
			count(*) FILTER(WHERE enabled) AS enabled,
			count(*) FILTER(WHERE enabled AND now()>=starts_at AND now()<opens_at) AS collecting,
			(SELECT max(completed_at) FROM public.consumer_receipts WHERE consumer_kind='wish_review.scan') AS last_scan
			FROM public.task_box_events`).Scan(&out).Error; e != nil {
			return e
		}
		if out.Database != name {
			return command.ErrInvalid
		}
		return tx.Raw(`SELECT kind,count(*) AS waiting,
			greatest(0,floor(extract(epoch FROM now()-min(created_at))))::bigint AS oldest,
			count(*) FILTER(WHERE status='attention') AS attention
			FROM public.work_items WHERE status IN ('pending','leased','retry_wait','attention')
			GROUP BY kind ORDER BY kind`).Scan(&out.Queue).Error
	}, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	return out, err
}
