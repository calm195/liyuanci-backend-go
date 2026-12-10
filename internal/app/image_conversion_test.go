package app

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/config"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

func TestImageConversionObjectsUseLocalOnlyInDevelopmentOrIntegration(t *testing.T) {
	runtime := RuntimeSettings{ObjectDirectory: t.TempDir(), LocalTest: true}
	for _, tc := range []struct {
		environment string
		mode        string
		valid       bool
	}{
		{"development", "development", true},
		{"integration", "business", true},
		{"production", "business", false},
		{"development", "business", false},
	} {
		store, closeStore, directory, err := imageConversionObjects(config.Config{Environment: tc.environment, Mode: tc.mode}, runtime, zap.NewNop())
		if (err == nil) != tc.valid {
			t.Fatalf("%s/%s 的本机存储准入不符：%v", tc.environment, tc.mode, err)
		}
		if tc.valid {
			if _, ok := store.(*local.Objects); !ok || !filepath.IsAbs(directory) {
				t.Fatalf("未复用已配置的本机对象目录：%T", store)
			}
			closeStore()
		}
	}
}

func TestImageConversionManifestGuards(t *testing.T) {
	target := imageConversionDigest([]byte("isolated database"))
	row := imageConversionRow{
		Entry: imageConversionEntry{
			Kind: "wish", ID: "2b8906bd-fc3d-44ab-9c3e-455e77232988", ByteSize: 97, Width: 32, Height: 32, OwnerPresent: true,
		},
		CurrentVersion: imageConversionDigest([]byte("synthetic legacy object")),
	}
	row.CurrentKey = row.Entry.legacyKey()
	manifest, err := planImageConversion([]imageConversionRow{row}, target)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "conversion.json")
	if err = writeImageConversionManifest(path, manifest, false); err != nil {
		t.Fatal(err)
	}
	if err = writeImageConversionManifest(path, manifest, false); !os.IsExist(err) {
		t.Fatalf("准备操作不能覆盖已有清单：%v", err)
	}
	loaded, err := readImageConversionManifest(path)
	if err != nil || loaded.validate(target) != nil || loaded.validate("other") == nil {
		t.Fatalf("清单目标校验不符：%+v %v", loaded, err)
	}
	row.Entry.OwnerPresent = false
	if _, err := imageConversionReferences([]imageConversionRow{row}, loaded); err == nil {
		t.Fatal("应拒绝迁移时已失去归属的图片")
	}
	loaded.Images = append(loaded.Images, loaded.Images[0])
	if err := loaded.validate(target); err == nil {
		t.Fatal("应拒绝同一图片重复出现")
	}
}

func TestPostgresImageConversion(t *testing.T) {
	dsn := testconfig.Value("whisper_text_test_dsn")
	if dsn == "" {
		t.Skip("需隔离 PostgreSQL，由 make integration 启用")
	}
	db, _, _ := applicationDatabase(t, dsn)
	ctx, log := context.Background(), zap.NewNop()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	codec, err := securedata.New(local.Keys{Key: bytes.Repeat([]byte{37}, 32), Logger: log}, log)
	must(err)
	objects := &local.Objects{Root: t.TempDir(), Logger: log}
	runner := imageConversion{db: db, codec: codec, objects: objects}
	picture := image.NewRGBA(image.Rect(0, 0, 32, 38))
	picture.SetRGBA(4, 4, color.RGBA{R: 200, B: 97, A: 255})
	var buffer bytes.Buffer
	must(png.Encode(&buffer, picture))
	pixels := buffer.Bytes()
	wishID, whisperID := uuid.NewString(), uuid.NewString()
	actor := uuid.NewString()
	must(db.Create(&entity.Account{ID: actor, Nickname: "合成迁移花名", Verification: "unverified"}).Error)
	oldVersions := map[string]string{}
	for _, image := range []imageConversionEntry{
		{Kind: "wish", ID: wishID}, {Kind: "whisper", ID: whisperID},
	} {
		wrapped, err := codec.Encrypt(ctx, securedata.Binding{Purpose: image.Kind + "_image", ObjectID: image.ID, Version: 1}, pixels)
		must(err)
		data, err := json.Marshal(wrapped)
		must(err)
		old, err := objects.PutOnce(ctx, image.legacyKey(), data)
		must(err)
		oldVersions[image.Kind] = old
		var owner any
		if image.Kind == "wish" {
			owner = actor
		}
		must(db.Table(imageConversionTableName(image.Kind)).Create(map[string]any{
			"id": image.ID, "owner_id": owner, "object_key": image.legacyKey(), "object_version": old,
			"byte_size": len(pixels), "width": picture.Bounds().Dx(), "height": picture.Bounds().Dy(),
			"scan_state": "pending", "installed_at": time.Now(), "removable_after": time.Now().Add(time.Hour),
		}).Error)
	}
	must(db.Exec("INSERT INTO public.resource_submission_qr(id, version, png) VALUES (?, ?, ?)", "3d51c3ae-6d50-4650-bb60-3fc5a2763740", 1, pixels).Error)
	path := filepath.Join(t.TempDir(), "conversion.json")
	target := imageConversionDigest([]byte("synthetic test target"))
	must(db.Connection(func(conn *gorm.DB) error {
		var locked bool
		must(conn.Raw("SELECT pg_try_advisory_lock(" + imageConversionLock + ")").Row().Scan(&locked))
		if !locked || runner.run(ctx, imageConversionPrepare, path, target) == nil {
			t.Fatal("并行的离线操作应被独占锁拒绝")
		}
		return conn.Exec("SELECT pg_advisory_unlock(" + imageConversionLock + ")").Error
	}))
	must(db.Exec("UPDATE public.wish_images SET upload_until = now() + interval '10 minutes' WHERE id = ?", wishID).Error)
	if err := runner.run(ctx, imageConversionPrepare, path, target); err == nil {
		t.Fatal("活跃上传预约期间不能转换")
	}
	must(db.Exec("UPDATE public.wish_images SET upload_until = NULL WHERE id = ?", wishID).Error)
	must(runner.run(ctx, imageConversionPrepare, path, target))
	must(runner.run(ctx, imageConversionPrepare, path, target))
	manifest, err := readImageConversionManifest(path)
	must(err)
	if !manifest.Prepared || len(manifest.Images) < 7 {
		t.Fatalf("转换清单缺少内容、随机头像种子或二维码：%+v", manifest)
	}
	must(runner.run(ctx, imageConversionSwitch, path, target))
	must(runner.run(ctx, imageConversionSwitch, path, target))
	if err := runner.run(ctx, imageConversionDiscard, path, target); err == nil {
		t.Fatal("仍被引用的对象不得回收")
	}
	for _, entry := range manifest.Images {
		if !entry.contentImage() {
			continue
		}
		reader, err := objects.Open(ctx, entry.newKey(), entry.ObjectVersion)
		must(err)
		stored, err := io.ReadAll(reader)
		must(err)
		must(reader.Close())
		if !bytes.Equal(stored, pixels) {
			t.Fatal("原图转换改变了数据")
		}
	}
	newID := uuid.NewString()
	must(db.Exec(`INSERT INTO public.wish_images(id, object_key, byte_size, width, height, removable_after)
		VALUES (?, ?, ?, 32, 38, now())`, newID, imageinput.ContentObjectKey("wish", newID), len(pixels)).Error)
	if err := runner.run(ctx, imageConversionRollback, path, target); err == nil {
		t.Fatal("已有新上传时不能执行快速回退")
	}
	must(db.Exec("DELETE FROM public.wish_images WHERE id = ?", newID).Error)
	must(runner.run(ctx, imageConversionRollback, path, target))
	must(runner.run(ctx, imageConversionRollback, path, target))
	must(runner.run(ctx, imageConversionDiscard, path, target))
	must(runner.run(ctx, imageConversionDiscard, path, target))
	for _, entry := range manifest.Images {
		if !entry.contentImage() {
			continue
		}
		var key, version, status string
		row := db.Table(imageConversionTableName(entry.Kind)).Select("object_key, object_version, scan_state").Where("id = ?", entry.ID).Row()
		must(row.Scan(&key, &version, &status))
		if key != entry.legacyKey() || version != oldVersions[entry.Kind] || status != "pending" {
			t.Fatal("快速回退改变了既有对象关联或审核状态")
		}
		reader, err := objects.Open(ctx, key, version)
		must(err)
		must(reader.Close())
		if reader, err = objects.Open(ctx, entry.newKey(), entry.ObjectVersion); err == nil {
			reader.Close()
			t.Fatal("无引用的准备副本应已清理")
		}
	}
}
