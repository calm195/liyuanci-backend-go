// Package workrunner 管理领域持久任务的数据库扫描、补偿及关闭生命周期。
package workrunner

import (
	"context"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/execution/durable"
)

// Scanner 共享消息处理与数据库补偿入口；实现必须遵守 context 并复核当前租约。
type Scanner interface {
	ProcessNext(context.Context) (durable.Consumption, error)
}

// Maintainer 允许领域提供独立的有界待办补偿，和扫描共用 Worker 的取消及等待生命周期。
type Maintainer interface{ Maintain(context.Context) error }

func maintenance(scanner Scanner) func(context.Context) error {
	if m, ok := scanner.(Maintainer); ok {
		return m.Maintain
	}
	return nil
}

// Config 保存数据库任务轮询间隔和单轮预算。
type Config struct {
	ScanInterval, OperationTimeout time.Duration
	Batch                          int
}

// Worker 拥有调度协程，数据库及供应商归宿主所有。
type Worker struct {
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
	logger *zap.Logger
}

// OpenDatabase 仅启动有界数据库补偿，不构造消息客户端或要求 Broker。
// ctx 只检查启动是否已取消；启动后由调用方通过 Close 停止任务并等待在途处理，
// 再释放数据库和供应商，避免启动超时导致已运行的后台任务意外退出。
func OpenDatabase(ctx context.Context, scanner Scanner, logger *zap.Logger, interval, timeout time.Duration) (*Worker, error) {
	return OpenBatch(ctx, scanner, logger, interval, timeout, 1)
}

// OpenBatch 显式允许独立的审核扫描器连续处理。未配置或设为一时，每轮只取一项。
func OpenBatch(ctx context.Context, scanner Scanner, logger *zap.Logger, interval, timeout time.Duration, batch int) (*Worker, error) {
	if batch < 0 || batch > 64 || scanner == nil || logger == nil || ctx.Err() != nil || interval < time.Millisecond || timeout <= 0 {
		return nil, durable.ErrInvalid
	}
	return startWorker(
		scanner.ProcessNext,
		logger,
		Config{ScanInterval: interval, OperationTimeout: timeout, Batch: batch},
		maintenance(scanner),
	), nil
}

func startWorker(scan func(context.Context) (durable.Consumption, error), logger *zap.Logger, cfg Config, maintain ...func(context.Context) error) *Worker {
	// 启动检查可能使用短期限 context；工作生命周期由 Close 独立控制。
	ctx, cancel := context.WithCancel(context.Background())
	w := &Worker{cancel: cancel, done: make(chan struct{}), logger: logger}
	var running sync.WaitGroup
	running.Add(1)
	go func() {
		defer running.Done()
		for ctx.Err() == nil {
			delay := scanBatch(ctx, scan, cfg, logger, time.Now)
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	for _, run := range maintain {
		if run != nil {
			running.Add(1)
			go func() {
				defer running.Done()
				poll(ctx, cfg.ScanInterval, cfg.OperationTimeout, logger, "maintenance", run)
			}()
		}
	}
	go func() {
		running.Wait()
		close(w.done)
	}()
	return w
}

// poll 每轮结束后才等待下一轮，失败和空队列均等待，避免异常时热循环与同职责重叠。
func poll(ctx context.Context, interval, timeout time.Duration, logger *zap.Logger, operation string, run func(context.Context) error) {
	for ctx.Err() == nil {
		start := time.Now()
		err := func() (err error) {
			bounded, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			defer func() {
				if recover() != nil {
					err = durable.ErrConfiguration
				}
			}()
			err = run(bounded)
			if err == nil {
				err = bounded.Err()
			}
			return err
		}()
		complete(logger, operation, start, err)
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// Close 幂等取消并等待所有在途任务，返回后宿主才可关闭数据库。
func (w *Worker) Close() (err error) {
	start := time.Now()
	defer func() { complete(w.logger, "close", start, err) }()
	w.once.Do(func() {
		w.cancel()
		<-w.done
	})
	return nil
}

func complete(logger *zap.Logger, operation string, start time.Time, err error) {
	result := "success"
	if err != nil {
		result = "failure"
	}
	// 不输出适配器原始错误，避免供应商地址、对象键及凭据越过日志边界。
	logger.Info(
		"领域工作调度完成",
		zap.String("operation", operation),
		zap.String("result", result),
		zap.Duration("duration", time.Since(start)),
	)
}

// scanBatch 只在已确认推进后续取。时间预算不截断已启动的事务。
func scanBatch(ctx context.Context, scan func(context.Context) (durable.Consumption, error), cfg Config, log *zap.Logger, now func() time.Time) time.Duration {
	start := now()
	for n := 1; ctx.Err() == nil; n++ {
		before := now()
		result, err := scanOne(ctx, scan, cfg.OperationTimeout)
		log.Info("扫描结果", zap.String("event", "scan_result"), zap.String("result", scanOutcome(result, err)), zap.Bool("applied", result.Applied),
			zap.Bool("missing", result.Missing), zap.Bool("deferred", result.Deferred), zap.Bool("cancelled", result.Cancelled),
			zap.Bool("replayed", result.Replayed), zap.Bool("failed", err != nil), zap.Duration("duration", now().Sub(before)))
		if err != nil || cfg.Batch <= 1 || result != (durable.Consumption{Applied: true}) {
			break
		}
		if n >= cfg.Batch || now().Sub(start) >= 250*time.Millisecond {
			return min(cfg.ScanInterval, 20*time.Millisecond)
		}
	}
	return cfg.ScanInterval
}

func scanOne(ctx context.Context, scan func(context.Context) (durable.Consumption, error), timeout time.Duration) (out durable.Consumption, err error) {
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	defer func() {
		if recover() != nil {
			err = durable.ErrConfiguration
		}
	}()
	out, err = scan(bounded)
	if err == nil {
		err = bounded.Err()
	}
	return
}

// 仅输出有限分类，外部错误及 panic 原文都不能出现在指标中。
func scanOutcome(result durable.Consumption, err error) string {
	switch err {
	case context.Canceled:
		return "stopped"
	case context.DeadlineExceeded:
		return "timeout"
	case nil:
	default:
		return "failure"
	}
	switch result {
	case durable.Consumption{Applied: true}:
		return "applied"
	case durable.Consumption{Replayed: true}:
		return "replayed"
	case durable.Consumption{Missing: true}:
		return "missing"
	case durable.Consumption{Cancelled: true}:
		return "cancelled"
	case durable.Consumption{Deferred: true}:
		return "deferred"
	case durable.Consumption{}:
		return "empty"
	default:
		return "invalid"
	}
}
