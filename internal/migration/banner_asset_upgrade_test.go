package migration

import (
	"context"
	"testing"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
)

func verifyBannerAssetUpgrade(t *testing.T) {
	t.Helper()
	_, db := applicationSchemaDB(t)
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
		if err := tx.Exec(string(ledger)).Error; err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.version >= 59 {
				break
			}
			if err := tx.Exec(string(entry.up)).Error; err != nil {
				return err
			}
			if err := tx.Create(&entity.SchemaMigration{Version: entry.version, Checksum: entry.checksum}).Error; err != nil {
				return err
			}
		}
		return nil
	}))
	must(db.Exec(`
INSERT INTO public.collection_events (id,title,intro,mode,opens_at,closes_at,published,version)
VALUES ('00000000-0000-4000-8000-000000000001','待保留活动','样例','info',now(),now()+interval '1 day',true,4);
INSERT INTO public.community_home_banners (id,title,image_asset_id,kind,target_value,position,online,version)
VALUES ('00000000-0000-4000-8000-000000000002','活动轮播','pavilion','event','00000000-0000-4000-8000-000000000001',3,true,9),
       ('00000000-0000-4000-8000-000000000003','已下线轮播','koi','profile','gh_fixture',8,false,6);
INSERT INTO public.command_receipts (actor_kind, actor_id, command_kind, key_hash, request_hash, result_ref, expires_at)
SELECT actor_kind, '00000000-0000-4000-8000-000000000004'::uuid, command_kind,
       decode(repeat('00', 32), 'hex'), decode(repeat('55', 32), 'hex'),
       '00000000-0000-4000-8000-000000000002'::uuid, now()-interval '1 day'
FROM (VALUES
    ('admin', 'POST /api/v1/admin/home/banners'),
    ('student', 'POST /api/v1/admin/home/banners'),
    ('admin', 'PATCH /api/v1/admin/home/banners/00000000-0000-4000-8000-000000000002')
) AS sources(actor_kind, command_kind);
`).Error)
	must(RunApplication(context.Background(), db, zap.NewNop(), "up"))
	var rows []entity.CommunityHomeBanner
	must(db.Order("position").Find(&rows).Error)
	if len(rows) != 2 || rows[0].Position != 3 || rows[0].Version != 9 || rows[0].ImageAssetID != "pavilion" ||
		!rows[0].Online || rows[0].Deleted || rows[0].Kind != "event" ||
		rows[1].Position != 8 || rows[1].Version != 6 || rows[1].ImageAssetID != "koi" || rows[1].Online || rows[1].Deleted {
		t.Fatal("迁移改变了存量轮播", rows)
	}
	var event entity.CollectionEvent
	must(db.Where("id = ?", rows[0].TargetValue).Take(&event).Error)
	if !event.Published || event.Version != 4 {
		t.Fatal("迁移改变了关联活动", event)
	}
	var images []entity.CommunityBannerAssetImage
	must(db.Find(&images).Error)
	preset := make(map[string]string, len(images))
	for _, image := range images {
		preset[image.ID] = image.MediaType
	}
	if len(preset) != 3 || preset["pavilion"] != "image/png" || preset["koi"] != "image/png" ||
		preset["home-hero-original"] != "image/jpeg" {
		t.Fatal("预置版本未完成兼容回填", images)
	}
	var hero entity.CommunityHomeHero
	must(db.Take(&hero).Error)
	if hero.ImageAssetID != nil || hero.Version != 1 || hero.CropX != 50 || hero.CropY != 50 || hero.CropScale != 1 {
		t.Fatal("固定首图初始不是包内默认", hero)
	}
	var receipts []entity.CommandReceipt
	must(db.Find(&receipts).Error)
	if len(receipts) != 3 {
		t.Fatal("升级丢失旧回执", receipts)
	}
	for _, row := range receipts {
		want := row.ActorKind == "admin" && row.CommandKind == "POST /api/v1/admin/home/banners"
		if row.LifecycleBound != want || row.ResultRef != rows[0].ID {
			t.Fatal("升级错误修改回执作用域或资源引用", row)
		}
	}
	assertComments(t, db)
}
