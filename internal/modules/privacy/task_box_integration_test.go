package privacy

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/migration"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

// TestPostgresTaskBoxDeletion 验证注销受理、事务回滚和重试不影响同一心愿的其他任务。
func TestPostgresTaskBoxDeletion(t *testing.T) {
	dsn := testconfig.Value("resource_test_dsn")
	if dsn == "" {
		t.Skip("需显式隔离 PostgreSQL")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	open := func(v string) *gorm.DB {
		db, err := gorm.Open(postgres.New(postgres.Config{DSN: v, PreferSimpleProtocol: true}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		must(err)
		pool, err := db.DB()
		must(err)
		t.Cleanup(func() { _ = pool.Close() })
		return db
	}
	parent := open(dsn)
	var base string
	must(parent.Raw("SELECT current_database()").Scan(&base).Error)
	if base != "postgres" && base != "liyuanci" && base != "whisper_test" {
		t.Fatal("拒绝非测试父库")
	}
	name := "box_cleanup_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	child := strings.Replace(dsn, "dbname="+base+" ", "dbname="+name+" ", 1)
	if child == dsn {
		t.Fatal("缺少显式测试库名")
	}
	must(parent.Exec("CREATE DATABASE " + name).Error)
	t.Cleanup(func() { must(parent.Exec("DROP DATABASE " + name).Error) })
	db := open(child)
	ctx, log := context.Background(), zap.NewNop()
	must(migration.Run(ctx, db, log, "up"))
	must(testconfig.ApplyDatabaseRoles(ctx, db, log))
	cleaner := open(child + " options='-c role=liyuanci_privacy_maintenance'")
	api := open(child + " options='-c role=liyuanci_api'")
	applicant, owner, peer, reporter := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{applicant, owner, peer, reporter} {
		must(db.Create(&entity.Account{ID: id, Nickname: "合成任务盒用户", Verification: "verified"}).Error)
	}
	staff, ref := uuid.NewString(), uuid.NewString()
	must(db.Create(&entity.AdminAccount{ID: staff, CredentialRef: &ref}).Error)
	event, wishID := uuid.NewString(), uuid.NewString()
	now := time.Now().UTC()
	must(db.Exec(`INSERT INTO public.task_box_events(id,name,description,starts_at,opens_at,enabled,started,category,tag,kinds)
 VALUES (?,'合成期次','清理测试',now()-interval '2 days',now()-interval '1 day',false,true,'合成分类','#合成','["运动"]')`, event).Error)
	must(db.Transaction(func(tx *gorm.DB) error {
		if e := tx.Exec(`INSERT INTO public.wishes(id,owner_id,task_box_event_id,task_box_epoch,category,current_content_version,campus,duration_days,state,published_at,first_published_at)
 VALUES(?,?,?,1,'task_box',1,'any',NULL,'published',now(),now())`, wishID, owner, event).Error; e != nil {
			return e
		}
		return tx.Create(&entity.WishVersion{WishID: wishID, ContentVersion: 1, BodyCipher: json.RawMessage(`{}`), SchoolDetectionVersion: "pending"}).Error
	}))

	add := func(actor, kind, parentID string) string {
		t.Helper()
		id := uuid.NewString()
		row := entity.TaskBoxEntry{ID: id, WishID: wishID, AuthorID: actor, Type: kind, Kind: "运动", Status: "approved", Screening: "clear", Version: 1, Revision: 1, CreatedAt: now, VisibleFrom: &now, Payload: json.RawMessage(`{"test":"encrypted"}`)}
		if parentID == "" {
			row.Receipt = &id
		} else {
			row.ParentID = &parentID
			row.ParentVersion = 1
		}
		if kind == "seal" {
			row.Status = "not_accepted"
			row.VisibleFrom = nil
		}
		must(db.Create(&row).Error)
		must(db.Create(&entity.TaskBoxLog{ID: uuid.NewString(), EventID: event, EntryID: &id, AdminID: staff, Action: "review", Version: 1, Snapshot: json.RawMessage(`{"test":"encrypted"}`), CreatedAt: now}).Error)
		if kind == "task" {
			must(db.Create(&entity.Notification{ID: uuid.NewString(), Type: "task_box_opened", TargetRef: id, RecipientID: owner}).Error)
		}
		return id
	}
	task := add(applicant, "task", "")
	feedback := add(owner, "feedback", task)
	other := add(peer, "task", "")
	kept := []string{other, add(owner, "feedback", other), add(owner, "image", other)}
	affected := []string{task, feedback, add(owner, "image", task), add(owner, "reply", task), add(reporter, "report", feedback), add(applicant, "reply", other), add(applicant, "seal", "")}
	must(db.Create(&entity.TaskBoxLog{ID: uuid.NewString(), EventID: event, AdminID: staff, Action: "configure", Version: 1, Snapshot: json.RawMessage(`{}`), CreatedAt: now}).Error)
	count := func(table, condition string, want int, args ...any) {
		t.Helper()
		var n int64
		must(db.Table("public."+table).Where(condition, args...).Count(&n).Error)
		if n != int64(want) {
			t.Fatalf("%s 的 %s 数量为 %d，预期 %d", table, condition, n, want)
		}
	}
	checkShared := func() {
		t.Helper()
		count("task_box_entries", "id IN ? AND status='approved' AND visible_from IS NOT NULL", len(kept), kept)
		count("task_box_logs", "entry_id IN ?", len(kept), kept)
		count("task_box_logs", "event_id=? AND entry_id IS NULL", 1, event)
		count("notifications", "target_ref=? AND recipient_id=?", 1, other, owner)
		count("wishes", "id=? AND state='published'", 1, wishID)
		count("accounts", "id IN ?", 3, []string{owner, peer, reporter})
	}
	// 未引用超过一天才回收。旧版密文未建索引的附件保留，已绑定图片不能提前清理。
	unused := add(owner, "image", other)
	recent := add(owner, "image", other)
	must(db.Exec("UPDATE public.task_box_entries SET created_at=now()-interval '25 hours' WHERE id IN ?", []string{unused, kept[2], affected[2]}).Error)
	must(db.Exec("UPDATE public.task_box_entries SET image_refs=jsonb_build_array(?::uuid) WHERE id=?", kept[2], kept[1]).Error)
	gc := Service{db: cleaner, logger: zap.NewNop()}
	gc.cfg.Command.Timeout = 5 * time.Second
	must(gc.cleanTaskBoxImages(ctx))
	count("task_box_entries", "id=? AND status='removed' AND payload IS NULL", 1, unused)
	count("task_box_entries", "id IN ? AND status='approved' AND payload IS NOT NULL", 3, []string{recent, kept[2], affected[2]})
	plan, err := wishCommentsPlan(ctx, api, applicant)
	must(err)
	if !slices.Contains(plan.Accounts, reporter) || !slices.Contains(plan.Accounts, owner) {
		t.Fatal("注销锁计划遗漏反馈人或举报人")
	}
	must(db.Exec("UPDATE public.accounts SET lifecycle='deleting' WHERE id=?", applicant).Error)
	must(api.Transaction(func(tx *gorm.DB) error { return activateWishComments(ctx, tx, applicant) }))
	count("task_box_entries", "id IN ? AND status='removed' AND visible_from IS NULL", len(affected), affected)
	checkShared()

	stop := errors.New("模拟清理提交前中断")
	err = cleaner.Transaction(func(tx *gorm.DB) error {
		if e := cleanAccount(tx, applicant); e != nil {
			return e
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal("预期回滚前的清理未完成", err)
	}
	count("task_box_entries", "id IN ? AND payload IS NOT NULL", len(affected), affected)
	count("task_box_logs", "entry_id IN ?", len(affected), affected)
	count("notifications", "target_ref=?", 1, task)
	checkShared()
	for range 2 {
		must(cleaner.Transaction(func(tx *gorm.DB) error { return cleanAccount(tx, applicant) }))
		count("task_box_entries", "id IN ? OR author_id=?", 0, affected, applicant)
		count("task_box_logs", "entry_id IN ?", 0, affected)
		count("notifications", "target_ref=?", 0, task)
		count("accounts", "id=?", 0, applicant)
		checkShared()
	}

	checkRemaining := func(id string, want bool) {
		t.Helper()
		n, err := AccountRemaining(ctx, cleaner, id)
		must(err)
		if (n > 0) != want {
			t.Fatalf("恢复核验残留数量与预期不符，共 %d 条", n)
		}
	}
	checkRemaining(applicant, false)
	checkRemaining(owner, true)

	// 愿主注销须连同他人投递、有效图片、过期未绑定图片和上传中的新图片清理。
	all := slices.Concat(kept, []string{unused, recent})
	count("task_box_entries", "wish_id=?", len(all), wishID)
	must(db.Exec("UPDATE public.accounts SET lifecycle='deleting' WHERE id=?", owner).Error)
	must(api.Transaction(func(tx *gorm.DB) error { return activateWishComments(ctx, tx, owner) }))
	count("task_box_entries", "id IN ? AND status='removed' AND visible_from IS NULL", len(all), all)
	count("task_box_entries", "id IN ? AND payload IS NOT NULL", 2, []string{kept[2], recent})
	count("task_box_entries", "id=? AND payload IS NULL", 1, unused)
	err = cleaner.Transaction(func(tx *gorm.DB) error {
		if e := cleanAccount(tx, owner); e != nil {
			return e
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal("愿主清理未执行到提交点", err)
	}
	checkRemaining(owner, true)
	count("task_box_entries", "id IN ?", len(all), all)
	count("task_box_logs", "entry_id IN ?", len(all), all)
	for range 2 {
		must(cleaner.Transaction(func(tx *gorm.DB) error { return cleanAccount(tx, owner) }))
		checkRemaining(owner, false)
		checkRemaining(applicant, false)
		count("task_box_entries", "wish_id=? OR author_id=?", 0, wishID, owner)
		count("task_box_logs", "event_id=? AND entry_id IS NOT NULL", 0, event)
		count("task_box_logs", "event_id=? AND entry_id IS NULL", 1, event)
		count("task_box_events", "id=?", 1, event)
		count("notifications", "target_ref IN ? OR recipient_id=?", 0, all, owner)
		count("wishes", "id=?", 0, wishID)
		count("accounts", "id IN ?", 2, []string{peer, reporter})
	}
}
