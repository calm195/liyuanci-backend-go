package migration

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"gorm.io/gorm"
)

// PreflightReport 仅含制品元数据和有限诊断，不暴露连接、目标名或 SQL。
type PreflightReport struct {
	Artifact       string   `json:"artifact_sha256,omitempty"`
	State          string   `json:"state"`
	Reason         string   `json:"reason,omitempty"`
	Current        int64    `json:"current"`
	Target         int64    `json:"target"`
	Catalog        string   `json:"catalog_sha256"`
	Pending        []string `json:"pending"`
	ColumnsChecked bool     `json:"columns_checked"`
	FollowUp       []string `json:"follow_up"`
}

type ledgerItem struct {
	Version  int64
	Checksum string
}

func readLedger(tx *gorm.DB) ([]ledgerItem, error) {
	var rows []ledgerItem
	err := tx.Raw("SELECT version, checksum FROM public.schema_migrations ORDER BY version").Scan(&rows).Error
	return rows, err
}

func prefixMismatch(rows []ledgerItem, entries []versionEntry) string {
	if len(rows) > len(entries) {
		return "ahead"
	}
	for i, row := range rows {
		if row.Version > int64(len(entries)) {
			return "ahead"
		}
		if row.Version != entries[i].version {
			return "gap"
		}
		if row.Checksum != entries[i].checksum {
			return "checksum"
		}
	}
	return ""
}

const businessObjects = `EXISTS(SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname IN ('public','evidence') AND c.relkind IN ('r','p','v','m','S','f') AND NOT(n.nspname='public' AND c.relname='schema_migrations'))`

// Preflight 用当前连接的只读一致性快照检查迁移条件，不调用迁移、建账、修复或授权。
func Preflight(ctx context.Context, db *gorm.DB, database, user string) (PreflightReport, error) {
	r := PreflightReport{State: "incomplete", Pending: []string{}, FollowUp: []string{"backup", "locks", "permissions", "initialization", "rollback"}}
	entries, err := loadVersions()
	if err != nil || len(entries) == 0 || db == nil || database == "" || user == "" {
		return r, errors.New("预检输入不完整")
	}
	h := sha256.New()
	for _, entry := range entries {
		h.Write([]byte(entry.name + "\n" + entry.checksum + "\n"))
	}
	r.Catalog = hex.EncodeToString(h.Sum(nil))
	r.Target = int64(len(entries))
	bounded, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	err = db.WithContext(bounded).Transaction(func(tx *gorm.DB) error {
		block := func(reason string) error { r.State = "blocked"; r.Reason = reason; return nil }
		var target struct{ Correct, Replica, Recovery, Ledger, Objects, Allowed, Busy bool }
		if e := tx.Raw(`SELECT current_database()=? AND current_user=? AS correct,
 pg_is_in_recovery() AS replica,
 to_regclass('public.recovery_schema_migrations') IS NOT NULL OR to_regclass('public.recovery_delete_journal') IS NOT NULL AS recovery,
 to_regclass('public.schema_migrations') IS NOT NULL AS ledger,
 `+businessObjects+` AS objects,
 has_schema_privilege(current_user,'public','USAGE') AND has_schema_privilege(current_user,'public','CREATE') AS allowed,
 EXISTS(SELECT 1 FROM pg_catalog.pg_locks WHERE locktype='advisory' AND granted AND classid=0 AND objid=624109173 AND objsubid=1
 AND database=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())) AS busy`, database, user).Scan(&target).Error; e != nil {
			return e
		}
		switch {
		case !target.Correct:
			return block("identity")
		case target.Replica:
			return block("replica")
		case target.Recovery:
			return block("recovery")
		case target.Busy:
			return block("migration_busy")
		case !target.Allowed:
			return block("permissions")
		}
		var rows []ledgerItem
		if target.Ledger {
			var allowed bool
			if e := tx.Raw(`SELECT has_table_privilege(current_user,'public.schema_migrations','SELECT')
 AND has_table_privilege(current_user,'public.schema_migrations','INSERT')
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_class WHERE oid='public.schema_migrations'::regclass AND relkind='r' AND NOT relrowsecurity AND pg_has_role(relowner,'USAGE'))`).Scan(&allowed).Error; e != nil {
				return e
			}
			if !allowed {
				return block("ledger_permissions")
			}
			var e error
			rows, e = readLedger(tx)
			if e != nil {
				return e
			}
		}
		r.Current = int64(len(rows))
		if len(rows) == 0 && target.Objects {
			return block("missing_ledger")
		}
		if why := prefixMismatch(rows, entries); why != "" {
			return block(why)
		}
		for _, entry := range entries[len(rows):] {
			r.Pending = append(r.Pending, entry.name)
		}
		switch {
		case r.Current == 0:
			r.State = "initialize"
		case r.Current == r.Target:
			r.State = "current"
		default:
			r.State = "upgrade"
		}
		// 只对有明确模型基准的版本核对。历史版本不能直接套用当前模型。
		if r.Current == r.Target || r.Current == 77 && r.Target == 78 {
			if e := validateColumnsAt(tx, businessModels(), r.Current != r.Target); e != nil {
				if bounded.Err() != nil {
					return bounded.Err()
				}
				return block("schema_drift")
			}
			r.ColumnsChecked = true
			// 0078 需要 ALTER TABLE，普通读写授权不能替代表所有权。
			if r.Current == 77 && r.Target == 78 {
				var owner bool
				if err := tx.Raw(`SELECT pg_has_role(relowner,'USAGE') FROM pg_catalog.pg_class
 WHERE oid='public.task_box_entries'::regclass`).Scan(&owner).Error; err != nil {
					return err
				}
				if !owner {
					return block("permissions")
				}
			}
		} else if r.Current > 0 {
			r.FollowUp = append(r.FollowUp, "historical_schema")
		}
		return nil
	}, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		r.State = "incomplete"
		r.Reason = "inspection"
		return r, errors.New("迁移预检未完成")
	}
	return r, nil
}
