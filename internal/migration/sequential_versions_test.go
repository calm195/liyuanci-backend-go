package migration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
)

// TestPostgresSequentialVersions 覆盖0032连续升级、旧原型校验和拒绝与本机同内容账本修正。
func TestPostgresSequentialVersions(t *testing.T) {
	_, db := applicationSchemaDB(t)
	ctx, log := context.Background(), zap.NewNop()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	entries, err := loadVersions()
	must(err)
	ledger, err := files.ReadFile("metadata/ledger.sql")
	must(err)
	must(db.Transaction(func(tx *gorm.DB) error {
		if e := tx.Exec(string(ledger)).Error; e != nil {
			return e
		}
		for _, entry := range entries {
			if entry.version > 32 {
				break
			}
			if e := tx.Exec(string(entry.up)).Error; e != nil {
				return e
			}
			if e := tx.Create(&entity.SchemaMigration{Version: entry.version, Checksum: entry.checksum}).Error; e != nil {
				return e
			}
		}
		return nil
	}))
	state := func(want int64) {
		t.Helper()
		var version int64
		must(db.Raw("SELECT COALESCE(max(version),0) FROM public.schema_migrations").Scan(&version).Error)
		if version != want {
			t.Fatalf("实际版本=%d 期望%d", version, want)
		}
	}
	state(32)
	if requireCurrentVersion(db) == nil {
		t.Fatal("0032误判为当前版本")
	}
	must(RunApplication(ctx, db, log, "up"))
	state(int64(len(entries)))
	must(requireCurrentVersion(db))
	must(ApplyApplicationPermissions(ctx, db, log))
	t.Run("历史多盒回填与逐次释放", func(t *testing.T) { exerciseOwnerSlotUpgrade(t, db) })
	t.Run("多期启用升级时保留收集期和原开盒时间", func(t *testing.T) {
		tx := db.Begin()
		defer tx.Rollback()
		if tx.Error != nil {
			t.Fatal(tx.Error)
		}
		last := entries[74]
		if err := rollbackVersion(tx, last); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Truncate(time.Second)
		type sample struct {
			start, open time.Duration
			enabled     bool
			started     bool
			version     int64
		}
		cases := []sample{
			{start: -time.Hour, open: time.Hour, enabled: true, version: 1},
			{start: -3 * time.Hour, open: -2 * time.Hour, started: true, version: 2},
			{start: 2 * time.Hour, open: 3 * time.Hour, version: 2},
		}
		var ids []string
		for _, row := range cases {
			id := uuid.NewString()
			ids = append(ids, id)
			if err := tx.Exec(`INSERT INTO public.task_box_events
				(id, name, description, category, tag, kinds, starts_at, opens_at, enabled)
				VALUES (?, '测试期次', '', '任务盒', '#校园', '["运动"]', ?, ?, true)`,
				id, now.Add(row.start), now.Add(row.open),
			).Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Exec(string(last.up)).Error; err != nil {
			t.Fatal(err)
		}
		for i, id := range ids {
			var row entity.TaskBoxEvent
			want := cases[i]
			if err := tx.Take(&row, "id = ?", id).Error; err != nil {
				t.Fatal(err)
			}
			if row.Enabled != want.enabled || row.Started != want.started || row.Version != want.version ||
				row.Epoch != want.version || !row.OpensAt.Equal(now.Add(want.open)) {
				t.Fatalf("第 %d 条期次升级错误：%+v", i+1, row)
			}
		}
	})
	for i := len(entries) - 1; i >= 40; i-- {
		must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[i]) }))
		state(entries[i].version - 1)
	}
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[39]) }))
	state(39)
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[38]) }))
	state(38)
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[37]) }))
	state(37)
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[36]) }))
	state(36)
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[35]) }))
	state(35)
	t.Run("恢复跨升级的唯一旧图且尊重新草稿动作", func(t *testing.T) {
		tx := db.Begin()
		must(tx.Error)
		defer tx.Rollback()
		newOwner := func() string {
			id := uuid.NewString()
			must(tx.Exec("INSERT INTO public.accounts(id,nickname) VALUES (?,?)", id, "合成账号").Error)
			return id
		}
		newAsset := func(owner, status, scan string, slot any) string {
			id := uuid.NewString()
			must(tx.Exec(`INSERT INTO public.assets(id,owner_id,purpose,encrypted_object_key,object_version,wrapped_key_ref,status,scan_status,student_card_slot)
				VALUES (?,?,'student_card','{}','synthetic','synthetic',?,?,?)`, id, owner, status, scan, slot).Error)
			return id
		}
		pending := newAsset(newOwner(), "pending", "pending", nil)
		approved := newAsset(newOwner(), "active", "approved", nil)
		changedOwner := newOwner()
		old := newAsset(changedOwner, "pending", "pending", nil)
		removed := newAsset(changedOwner, "failed", "rejected", "removed")
		ambiguousOwner := newOwner()
		ambiguous := newAsset(ambiguousOwner, "pending", "pending", nil)
		newAsset(ambiguousOwner, "active", "approved", nil)
		must(tx.Exec(string(entries[35].up)).Error)
		for _, check := range []struct{ id, slot string }{{pending, "candidate"}, {approved, "current"}, {old, ""}, {ambiguous, ""}, {removed, "removed"}} {
			var row entity.Asset
			must(tx.Where("id=?", check.id).Take(&row).Error)
			if row.StudentCardSlot == nil && check.slot != "" || row.StudentCardSlot != nil && *row.StudentCardSlot != check.slot {
				t.Fatalf("恢复槽位与预期 %q 不符", check.slot)
			}
			if row.ScannedAt != nil || (row.StudentCardCleanupAt != nil) != (check.id == removed) {
				t.Fatal("迁移错误补写扫描时间或清理任务")
			}
		}
	})
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[34]) }))
	state(34)
	if db.Migrator().HasTable(&entity.RandomProfileAvatar{}) {
		t.Fatal("0035回退未删除随机资料表")
	}
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[33]) }))
	state(33)
	if db.Migrator().HasColumn(&entity.Asset{}, "student_card_slot") {
		t.Fatal("认证草稿回退未清除新增字段")
	}
	last := entries[32]
	// 使用公开down同一个内部版本回退函数，在独立空审计表验证只删除33账本。
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, last) }))
	state(32)
	if db.Migrator().HasTable(&entity.MatchmakingTraitMaintenanceAudit{}) {
		t.Fatal("0033回退未删除自身表")
	}
	if !db.Migrator().HasColumn(&entity.MatchmakingTrait{}, "category") {
		t.Fatal("0033回退误删0032结构")
	}
	for _, versions := range [][]int64{{33}, {34}, {33, 34}, {35}} {
		for _, version := range versions {
			must(db.Create(&entity.SchemaMigration{Version: version, Checksum: "retired-prototype"}).Error)
		}
		for _, direction := range []string{"up", "down"} {
			err := RunApplication(ctx, db, log, direction)
			if err == nil {
				t.Fatalf("旧账本%v被%s接纳", versions, direction)
			}
			if len(versions) == 1 && versions[0] == 33 && !strings.Contains(err.Error(), "校验和") {
				t.Fatalf("旧0033未按SQL校验和拒绝：%v", err)
			}
		}
		if requireCurrentVersion(db) == nil || ApplyApplicationPermissions(ctx, db, log) == nil {
			t.Fatal("旧账本通过当前状态/权限校验")
		}
		if db.Migrator().HasTable(&entity.MatchmakingTraitMaintenanceAudit{}) {
			t.Fatal("拒绝旧账本时却创建0033结构")
		}
		must(db.Where("version IN ?", versions).Delete(&entity.SchemaMigration{}).Error)
		state(32)
	}
	must(RunApplication(ctx, db, log, "up"))
	state(int64(len(entries)))
	for i := len(entries) - 1; i >= 40; i-- {
		must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[i]) }))
		state(entries[i].version - 1)
	}
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[39]) }))
	state(39)
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[38]) }))
	state(38)
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[37]) }))
	state(37)
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[36]) }))
	state(36)
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[35]) }))
	state(35)
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[34]) }))
	state(34)
	if db.Migrator().HasTable(&entity.RandomProfileAvatar{}) {
		t.Fatal("0035回退未删除随机资料表")
	}
	must(db.Transaction(func(tx *gorm.DB) error { return rollbackVersion(tx, entries[33]) }))
	state(33)
	var before, after entity.SchemaMigration
	must(db.Where("version=?", 33).Take(&before).Error)
	// 本机未交付构建曾以35记录完全相同SQL；仅核实内容后可显式修正编号。
	// 应用迁移本身仍拒绝跳号，不能替运维自动改写账本或接纳旧原型结构。
	must(db.Model(&entity.SchemaMigration{}).Where("version=? AND checksum=?", 33, last.checksum).Update("version", 35).Error)
	state(35)
	if RunApplication(ctx, db, log, "up") == nil {
		t.Fatal("同内容跳号账本未经显式修正却被接纳")
	}
	must(db.Model(&entity.SchemaMigration{}).Where("version=? AND checksum=?", 35, last.checksum).Update("version", 33).Error)
	state(33)
	must(RunApplication(ctx, db, log, "up"))
	state(int64(len(entries)))
	must(requireCurrentVersion(db))
	must(db.Where("version=?", 33).Take(&after).Error)
	if before.Checksum != after.Checksum || !before.AppliedAt.Equal(after.AppliedAt) {
		t.Fatal("仅修正编号却改变校验和或原应用时间")
	}
	// 公开down仍只支持整体空库回退，确保连续账本与结构全部回退。
	must(RunApplication(ctx, db, log, "down"))
	state(0)
}
