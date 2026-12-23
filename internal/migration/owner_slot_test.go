package migration

import (
	"testing"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// 还原到旧版后再造存量数据，避免用新建稿路径伪造多盒。
func exerciseOwnerSlotUpgrade(t *testing.T, db *gorm.DB) {
	tx := db.Begin()
	defer tx.Rollback()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	must(tx.Error)
	entries, err := loadVersions()
	must(err)
	for i := len(entries) - 1; i >= 75; i-- {
		must(rollbackVersion(tx, entries[i]))
	}
	event, owner := uuid.NewString(), uuid.NewString()
	first, second, draft := uuid.NewString(), uuid.NewString(), uuid.NewString()
	must(tx.Exec("INSERT INTO public.accounts(id,nickname) VALUES (?,?)", owner, "同一期多盒").Error)
	must(tx.Exec(`INSERT INTO public.task_box_events(id,name,description,category,tag,kinds,starts_at,opens_at) VALUES (?,'一盒','','活动','#活动','["运动"]',now(),now()+interval '1 day')`, event).Error)
	must(tx.Exec(`INSERT INTO public.wishes(id,owner_id,task_box_event_id,state,current_content_version,category,campus,duration_days,published_at)
 VALUES(?,?,?,'published',1,'task_box','wushan',null,now()-interval '1 day'),
 (?,?,?,'published',1,'task_box','wushan',null,now()),
 (?,?,?,'draft',1,'task_box','wushan',null,null)`, first, owner, event, second, owner, event, draft, owner, event).Error)
	must(tx.Exec(`INSERT INTO public.wish_versions(wish_id,content_version,body_cipher,school_detection_version)
 SELECT id,1,'{}','pending' FROM public.wishes WHERE owner_id=?`, owner).Error)
	must(tx.Exec("SET CONSTRAINTS ALL IMMEDIATE").Error)
	must(tx.Exec(string(entries[75].up)).Error)
	check := func(id string) {
		t.Helper()
		var actual []string
		must(tx.Raw("SELECT wish_id FROM public.task_box_owner_slots WHERE event_id=? AND owner_id=?", event, owner).Scan(&actual).Error)
		if id == "" && len(actual) == 0 {
			return
		}
		if len(actual) != 1 || actual[0] != id {
			t.Fatalf("占位选取错误，期望 %s，实际 %v", id, actual)
		}
	}
	check(first)
	must(tx.Exec("UPDATE public.wishes SET operational_hidden=true WHERE id=?", first).Error)
	check(second)
	must(tx.Exec("UPDATE public.wishes SET state='withdrawn' WHERE id=?", second).Error)
	check(draft)
	must(tx.Exec("UPDATE public.wishes SET draft_deleted_at=now() WHERE id=?", draft).Error)
	check("")
	must(tx.Exec("UPDATE public.wishes SET operational_hidden=false WHERE id=?", first).Error)
	check(first)
}
