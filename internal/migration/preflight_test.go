package migration

import (
	"context"
	"reflect"
	"testing"

	"go.uber.org/zap"
)

// TestPostgresPreflight 使用普通业务库所有者，对照真实升级前后结构及账本。
func TestPostgresPreflight(t *testing.T) {
	admin, db := applicationSchemaDB(t)
	ctx := t.Context()
	log := zap.NewNop()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	var name, user string
	must(db.Raw("SELECT current_database(),current_user").Row().Scan(&name, &user))
	check := func(state, reason string) PreflightReport {
		t.Helper()
		before := schemaSnapshot(t, db)
		report, e := Preflight(ctx, db, name, user)
		must(e)
		if report.State != state || report.Reason != reason || len(report.Catalog) != 64 || !reflect.DeepEqual(before, schemaSnapshot(t, db)) {
			t.Fatal("预检状态不符或结构被修改", report.State, report.Reason)
		}
		return report
	}
	empty := check("initialize", "")
	if len(empty.Pending) != int(empty.Target) {
		t.Fatal("初始化清单不全")
	}
	must(db.Exec("CREATE TABLE public.sample(id integer)").Error)
	check("blocked", "missing_ledger")
	if UpgradeFrom(ctx, db, log, 0) == nil {
		t.Fatal("空库预检后新增对象未阻断")
	}
	must(db.Exec("DROP TABLE public.sample").Error)
	must(db.Exec("CREATE TABLE public.recovery_delete_journal(id integer)").Error)
	check("blocked", "recovery")
	must(db.Exec("DROP TABLE public.recovery_delete_journal").Error)
	bad, e := Preflight(ctx, db, name, user+"_wrong")
	must(e)
	if bad.Reason != "identity" {
		t.Fatal("未拒绝错误目标")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, e := Preflight(cancelled, db, name, user); e == nil {
		t.Fatal("取消后预检通过")
	}
	held := admin.Begin()
	defer held.Rollback()
	must(held.Exec("SELECT pg_advisory_xact_lock(624109173)").Error)
	check("blocked", "migration_busy")
	must(held.Rollback().Error)
	must(UpgradeFrom(ctx, db, log, 0))
	ledger, e := readLedger(db)
	must(e)
	must(db.Exec("REVOKE INSERT ON public.schema_migrations FROM CURRENT_USER").Error)
	check("blocked", "ledger_permissions")
	must(db.Exec("GRANT INSERT ON public.schema_migrations TO CURRENT_USER").Error)
	current := check("current", "")
	if !current.ColumnsChecked || current.Current != empty.Target {
		t.Fatal(current)
	}
	if UpgradeFrom(ctx, db, log, 0) == nil {
		t.Fatal("版本漂移仍可升级")
	}
	must(db.Exec("UPDATE public.schema_migrations SET checksum='bad' WHERE version=1").Error)
	check("blocked", "checksum")
	must(db.Exec("UPDATE public.schema_migrations SET checksum=? WHERE version=1", ledger[0].Checksum).Error)
	must(db.Exec("UPDATE public.schema_migrations SET version=? WHERE version=2", empty.Target+1).Error)
	check("blocked", "gap")
	must(db.Exec("UPDATE public.schema_migrations SET version=2 WHERE version=?", empty.Target+1).Error)
	must(db.Exec("INSERT INTO public.schema_migrations(version,checksum) VALUES (?,'future')", empty.Target+1).Error)
	check("blocked", "ahead")
	must(db.Exec("DELETE FROM public.schema_migrations WHERE version=?", empty.Target+1).Error)
	if empty.Target == 78 {
		for _, drift := range [][2]string{
			{"screen_attention SET DEFAULT true", "screen_attention SET DEFAULT false"},
			{"screen_attempts DROP NOT NULL", "screen_attempts SET NOT NULL"},
			{"screen_next_at TYPE timestamp", "screen_next_at TYPE timestamptz"},
		} {
			const alter = "ALTER TABLE public.task_box_entries ALTER COLUMN "
			must(db.Exec(alter + drift[0]).Error)
			check("blocked", "schema_drift")
			if UpgradeFrom(ctx, db, log, 78) == nil {
				t.Fatal("字段语义漂移仍可升级", drift[0])
			}
			must(db.Exec(alter + drift[1]).Error)
			check("current", "")
		}
		must(db.Exec("ALTER TABLE public.task_box_entries DROP COLUMN screen_attention").Error)
		check("blocked", "schema_drift")
		if UpgradeFrom(ctx, db, log, 78) == nil {
			t.Fatal("预检后字段缺失未阻断")
		}
		must(db.Exec("ALTER TABLE public.task_box_entries DROP COLUMN screen_attempts,DROP COLUMN screen_next_at").Error)
		must(db.Exec("DELETE FROM public.schema_migrations WHERE version=78").Error)
		report := check("upgrade", "")
		if !report.ColumnsChecked || len(report.Pending) != 1 || report.Current != 77 {
			t.Fatal(report)
		}
		must(UpgradeFrom(ctx, db, log, 77))
		check("current", "")
	}
	after, e := readLedger(db)
	must(e)
	if !reflect.DeepEqual(ledger, after) {
		t.Fatal("账本不一致")
	}
}
