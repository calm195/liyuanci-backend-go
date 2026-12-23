package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/calm195/liyuanci-backend-go/internal/config"
	"github.com/calm195/liyuanci-backend-go/internal/migration"
)

// RunPreflight 返回 0 表示只读检查完成，2 为目标冲突，3 为检查无法完成。
func RunPreflight(ctx context.Context, path string, out io.Writer) int {
	report := migration.PreflightReport{State: "incomplete", Reason: "configuration"}
	emit := func(code int) int {
		if json.NewEncoder(out).Encode(report) != nil {
			return 3
		}
		return code
	}
	c, e := config.Load(path)
	if e != nil || c.Database.DSN == "" {
		return emit(3)
	}
	db, e := gorm.Open(postgres.New(postgres.Config{DSN: c.Database.DSN, PreferSimpleProtocol: true}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent), DisableAutomaticPing: true})
	if e != nil {
		return emit(3)
	}
	pool, e := db.DB()
	if e != nil {
		return emit(3)
	}
	defer pool.Close()
	executable, e := os.Executable()
	if e != nil {
		return emit(3)
	}
	file, e := os.Open(executable)
	if e != nil {
		return emit(3)
	}
	defer file.Close()
	h := sha256.New()
	if _, e = io.Copy(h, file); e != nil {
		return emit(3)
	}
	report, e = migration.Preflight(ctx, db, c.Database.Name, c.Database.User)
	report.Artifact = hex.EncodeToString(h.Sum(nil))
	if e != nil {
		return emit(3)
	}
	if report.State == "blocked" {
		return emit(2)
	}
	return emit(0)
}
