package app

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/config"
	"github.com/calm195/liyuanci-backend-go/internal/platform"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

const (
	imageConversionPrepare  = "prepare-image-conversion"
	imageConversionSwitch   = "switch-image-conversion"
	imageConversionRollback = "rollback-image-conversion"
	imageConversionDiscard  = "discard-image-conversion"
	imageConversionLock     = "hashtext('liyuanci:image-conversion')::bigint"
)

type imageConversion struct {
	db      *gorm.DB
	objects imageinput.PNGObjects
	codec   *securedata.Codec
}

// RunImageConversion 只由显式运维命令调用。对象转换、数据库切换和回退分别执行。
func RunImageConversion(ctx context.Context, path, action, manifestPath string, quiesced bool) (err error) {
	if manifestPath == "" || !quiesced {
		return errors.New("请指定迁移清单，并确认已停止图片写入、归属变更和清理任务")
	}
	switch action {
	case imageConversionPrepare, imageConversionSwitch, imageConversionRollback, imageConversionDiscard:
	default:
		return errors.New("旧图转换操作无效")
	}
	log, err := zap.NewProduction()
	if err != nil {
		return errors.New("无法创建转换日志")
	}
	defer func() { _ = log.Sync() }()
	defer finish(log, action, time.Now(), &err)
	settings, err := config.Load(path)
	if err != nil || settings.Database.DSN == "" {
		return errors.New("旧图转换需要有效的环境 YAML 和数据库配置")
	}
	runtime := settings.Business.Runtime
	if settings.Mode == "whispers" {
		runtime = settings.Whispers
	}
	if len(runtime.WrapKey) != 32 {
		return errors.New("旧图转换需要该业务环境的原有密钥配置")
	}
	db, closeDB, err := platform.OpenRuntimeDatabaseWithLimits(ctx, settings.Database.DSN, log, 2, 1)
	if err != nil {
		return errors.New("旧图转换无法取得受限数据库连接")
	}
	defer closeDB()
	objects, closeObjects, localDirectory, err := imageConversionObjects(settings, runtime, log)
	if err != nil {
		return err
	}
	defer closeObjects()
	codec, err := securedata.New(local.Keys{Key: runtime.WrapKey, Logger: zap.NewNop()}, zap.NewNop())
	if err != nil {
		return errors.New("旧图转换无法装配原有密钥")
	}
	target, _ := json.Marshal([]string{
		settings.Environment, settings.Database.Host, strconv.Itoa(settings.Database.Port), settings.Database.Name,
		runtime.Tencent.Bucket, runtime.Tencent.Region, runtime.Tencent.ObjectURL, runtime.Tencent.ObjectPrefix, localDirectory,
	})
	runner := imageConversion{db: db, objects: objects, codec: codec}
	if err := runner.run(ctx, action, manifestPath, imageConversionDigest(target)); err != nil {
		return err
	}
	// 日志只报告操作和结果，清单路径、对象名和摘要不输出。
	return nil
}

func imageConversionObjects(settings config.Config, runtime RuntimeSettings, log *zap.Logger) (imageinput.PNGObjects, func(), string, error) {
	if runtime.Tencent.Enabled {
		objects, err := openObjectGateway(runtime, (8<<20)+1, log)
		if err != nil || objects == nil {
			return nil, nil, "", errors.New("旧图转换无法初始化 COS 客户端")
		}
		return objects, objects.Close, "", nil
	}
	// 仅开发和隔离运行使用现有本机对象目录，生产继续要求显式 COS 配置。
	localMode := (settings.Environment == "development" && settings.Mode == "development") ||
		(settings.Environment == "integration" && runtime.LocalTest)
	if !localMode || !filepath.IsAbs(runtime.ObjectDirectory) {
		return nil, nil, "", errors.New("旧图转换需要 COS 或当前开发环境的本机对象目录")
	}
	directory, err := filepath.EvalSymlinks(runtime.ObjectDirectory)
	if err != nil {
		return nil, nil, "", errors.New("旧图转换无法定位本机对象目录")
	}
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() {
		return nil, nil, "", errors.New("旧图转换需要已初始化的本机对象目录")
	}
	return &local.Objects{Root: directory, Logger: log}, func() {}, directory, nil
}

func (c imageConversion) run(ctx context.Context, action, path, target string) error {
	// 对象回读与后续引用提交之间也必须互斥，避免另一个离线操作清理已核验但尚未引用的副本。
	return c.db.WithContext(ctx).Connection(func(conn *gorm.DB) (err error) {
		var locked bool
		if e := conn.Raw("SELECT pg_try_advisory_lock(" + imageConversionLock + ")").Row().Scan(&locked); e != nil {
			discardImageConversionConnection(conn)
			return errors.New("无法核对旧图转换独占锁")
		}
		if !locked {
			return errors.New("无法取得旧图转换独占锁，请核对其他离线操作")
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			var released bool
			e := conn.WithContext(cleanup).Raw("SELECT pg_advisory_unlock(" + imageConversionLock + ")").Row().Scan(&released)
			if e != nil || !released {
				// 解锁异常时丢弃底层会话，不把可能仍持锁的连接还给连接池。
				discardImageConversionConnection(conn)
				if err == nil {
					err = errors.New("转换锁释放异常，请核对结果后按原清单重试")
				}
			}
		}()
		c.db = conn
		return c.runLocked(ctx, action, path, target)
	})
}

func discardImageConversionConnection(db *gorm.DB) {
	if leased, ok := db.Statement.ConnPool.(*sql.Conn); ok {
		_ = leased.Raw(func(any) error { return driver.ErrBadConn })
	}
}

func (c imageConversion) runLocked(ctx context.Context, action, path, target string) error {
	manifest, err := readImageConversionManifest(path)
	if action == imageConversionPrepare && errors.Is(err, os.ErrNotExist) {
		rows, err := loadImageConversionSnapshot(ctx, c.db)
		if err != nil {
			return err
		}
		manifest, err = planImageConversion(rows, target)
		if err != nil {
			return err
		}
		// 开始写入前持久化候选键，使不完整批次也可定位、重跑或明确清理。
		if err = writeImageConversionManifest(path, manifest, false); err != nil {
			return errors.New("无法独占创建私有迁移清单")
		}
	} else if err != nil {
		return errors.New("无法载入私有迁移清单")
	}
	if err = manifest.validate(target); err != nil {
		return err
	}
	switch action {
	case imageConversionPrepare:
		return c.prepare(ctx, path, manifest)
	case imageConversionSwitch, imageConversionRollback:
		return c.changeReferences(ctx, manifest, action == imageConversionRollback)
	case imageConversionDiscard:
		return c.discard(ctx, manifest)
	default:
		return errors.New("旧图转换操作无效")
	}
}

func (c imageConversion) prepare(ctx context.Context, path string, manifest imageConversionManifest) error {
	if err := checkImageConversionWork(c.db.WithContext(ctx)); err != nil {
		return err
	}
	rows, err := loadImageConversionSnapshot(ctx, c.db)
	if err != nil {
		return err
	}
	state, err := imageConversionReferences(rows, manifest)
	if err != nil || state != imageReferencesOld {
		return errors.New("预转换需要原有图片引用，请核对维护状态及清单")
	}
	for i := range manifest.Images {
		image := &manifest.Images[i]
		if err = c.processImage(ctx, image, manifest.Prepared); err != nil {
			return imageConversionFailure(*image, err)
		}
	}
	manifest.Prepared = true
	if err = manifest.validate(manifest.Target); err != nil {
		return err
	}
	if err = writeImageConversionManifest(path, manifest, true); err != nil {
		return errors.New("无法发布已核验的迁移清单")
	}
	return nil
}

func (c imageConversion) changeReferences(ctx context.Context, manifest imageConversionManifest, rollback bool) error {
	if !manifest.Prepared {
		return errors.New("迁移清单尚未完成对象转换和回读校验")
	}
	if err := checkImageConversionWork(c.db.WithContext(ctx)); err != nil {
		return err
	}
	for _, image := range manifest.Images {
		if rollback {
			data, err := c.source(ctx, image)
			clear(data)
			if err != nil {
				return imageConversionFailure(image, err)
			}
		} else if err := c.processImage(ctx, &image, true); err != nil {
			return imageConversionFailure(image, err)
		}
	}
	// COS 校验完成后才取锁。事务内复核全量集合和任务状态，任何变化均整批拒绝。
	return c.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockImageConversionTables(tx); err != nil {
			return err
		}
		if err := checkImageConversionWork(tx); err != nil {
			return err
		}
		rows, err := loadImageConversionRows(tx)
		if err != nil {
			return err
		}
		state, err := imageConversionReferences(rows, manifest)
		if err != nil {
			return err
		}
		if rollback && state == imageReferencesOld || !rollback && state == imageReferencesNew {
			return nil
		}
		for _, image := range manifest.Images {
			if err := updateImageConversionReference(tx, image, rollback); err != nil {
				return err
			}
		}
		return nil
	})
}

func (c imageConversion) discard(ctx context.Context, manifest imageConversionManifest) error {
	remover, ok := c.objects.(interface {
		RemovePreparedImageObject(context.Context, string) error
	})
	if !ok {
		return errors.New("当前对象客户端不支持安全清理准备副本")
	}
	return c.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockImageConversionTables(tx); err != nil {
			return err
		}
		if err := checkImageConversionWork(tx); err != nil {
			return err
		}
		for _, image := range manifest.Images {
			var count int64
			err := tx.Table(imageConversionTableName(image.Kind)).Where("object_key = ?", image.newKey()).Count(&count).Error
			if err != nil || count != 0 {
				return errors.New("准备副本仍有数据库引用或无法核对引用，已停止清理")
			}
		}
		for _, image := range manifest.Images {
			for _, key := range image.newKeys() {
				if err := remover.RemovePreparedImageObject(ctx, key); err != nil {
					return imageConversionFailure(image, errors.New("清理准备副本失败，可再次执行"))
				}
			}
		}
		return nil
	})
}

func imageConversionFailure(image imageConversionEntry, err error) error {
	return fmt.Errorf("%s 图片 %s 的转换检查失败：%w", image.Kind, image.ID, err)
}

func (c imageConversion) source(ctx context.Context, image imageConversionEntry) ([]byte, error) {
	var data []byte
	if image.contentImage() {
		var err error
		data, err = c.decrypt(ctx, image)
		if err != nil {
			return nil, err
		}
	} else {
		query := c.db.WithContext(ctx).Table(imageConversionTableName(image.Kind)).Select("png").Where("id = ?", image.ID)
		if image.Kind == "submission_qr" {
			query = query.Where("version = ?", image.Revision)
		}
		if err := query.Row().Scan(&data); err != nil || imageConversionDigest(data) != digestHex(image.LegacyVersion) {
			clear(data)
			return nil, errors.New("数据库源图片已变化或无法读取")
		}
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 || config.Width > (16<<20)/config.Height ||
		int64(len(data)) != image.ByteSize ||
		image.contentImage() && (config.Width != image.Width || config.Height != image.Height) {
		clear(data)
		return nil, errors.New("源图片的格式、大小或尺寸与记录不符")
	}
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		clear(data)
		return nil, errors.New("源 PNG 图片无法完整解码")
	}
	return data, nil
}

func (c imageConversion) decrypt(ctx context.Context, image imageConversionEntry) ([]byte, error) {
	reader, err := c.objects.Open(ctx, image.legacyKey(), image.LegacyVersion)
	if err != nil {
		return nil, errors.New("旧密文对象缺失或摘要不符")
	}
	defer reader.Close()
	raw, err := io.ReadAll(io.LimitReader(reader, (8<<20)+1))
	defer clear(raw)
	if err != nil || len(raw) > 8<<20 || imageConversionDigest(raw) != digestHex(image.LegacyVersion) {
		return nil, errors.New("无法读取并校验旧密文")
	}
	var envelope securedata.Envelope
	if err = json.Unmarshal(raw, &envelope); err != nil {
		return nil, errors.New("旧图片信封格式无效")
	}
	data, err := c.codec.Decrypt(ctx, securedata.Binding{Purpose: image.Kind + "_image", ObjectID: image.ID, Version: 1}, envelope)
	if err != nil {
		return nil, errors.New("无法以原有用途和图片标识认证解密")
	}
	return data, nil
}

func (c imageConversion) processImage(ctx context.Context, image *imageConversionEntry, verify bool) error {
	data, err := c.source(ctx, *image)
	if err != nil {
		return err
	}
	defer clear(data)
	key := image.newKey()
	store := checkedImageConversionStore{objects: c.objects}
	if verify {
		store.expected = map[string]string{
			key: image.ObjectVersion,
			imageinput.ContentVariantKey(key, "thumbnail"): image.ThumbnailVersion,
			imageinput.ContentVariantKey(key, "preview"):   image.PreviewVersion,
		}
	}
	if !image.contentImage() {
		version, err := store.PutOnce(ctx, key, data)
		if err == nil {
			image.ObjectVersion = version
		}
		return err
	}
	versions, err := imageinput.StoreContentImage(ctx, store, key, data)
	if err == nil {
		image.ObjectVersion = versions.Original
		image.ThumbnailVersion = versions.Thumbnail
		image.PreviewVersion = versions.Preview
	}
	return err
}

type checkedImageConversionStore struct {
	objects  imageinput.PNGObjects
	expected map[string]string
}

// PutOnce 在准备阶段写入并逐字节回读，核验阶段只读。两阶段共用同一展示图生成逻辑。
func (s checkedImageConversionStore) PutOnce(ctx context.Context, key string, data []byte) (string, error) {
	version := s.expected[key]
	if s.expected == nil {
		var err error
		version, err = s.objects.PutOnce(ctx, key, data)
		if err != nil {
			return "", errors.New("无法写入新私有对象")
		}
	}
	if imageConversionDigest(data) != digestHex(version) {
		return "", errors.New("新对象的存储摘要与源图片不符")
	}
	reader, err := s.objects.Open(ctx, key, version)
	if err != nil {
		return "", errors.New("新对象无法回读")
	}
	defer reader.Close()
	actual, err := io.ReadAll(io.LimitReader(reader, int64(len(data))+1))
	defer clear(actual)
	if err != nil || !bytes.Equal(actual, data) {
		return "", errors.New("新对象回读与预期字节不符")
	}
	return version, nil
}
