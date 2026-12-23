package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"time"

	"go.uber.org/zap"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/calm195/liyuanci-backend-go/internal/config"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

type imageInventoryRow struct {
	Kind              string `json:"kind"`
	ID                string `json:"image_id"`
	ScanState         string `json:"scan_state"`
	VersionReferences int64  `json:"version_references"`
	ByteSize          int64  `json:"image_bytes"`
	State             string `json:"state"`
	UploadReserved    bool   `json:"upload_reserved"`
	UploadActive      bool   `json:"upload_active"`
	ObjectCheck       string `json:"object_check" gorm:"-"`
	ObjectKey         string `json:"-"`
	ObjectVersion     string `json:"-"`
}

type imageInventoryReport struct {
	Images              []imageInventoryRow `json:"images"`
	States              map[string]int      `json:"states"`
	ObjectChecks        map[string]int      `json:"object_checks"`
	RandomProfileImages int64               `json:"random_profile_images_in_database"`
	SubmissionQRImages  int64               `json:"submission_qr_images_in_database"`
}

// RunImageInventory 启动独立只读盘点，输出数据库快照及私有对象读回结果。
func RunImageInventory(ctx context.Context, path string, output io.Writer, storageOnly bool) error {
	settings, err := config.Load(path)
	if err != nil || settings.Database.DSN == "" {
		return errors.New("旧图盘点需要有效的环境 YAML 和数据库配置")
	}
	db, err := gorm.Open(postgres.New(postgres.Config{DSN: settings.Database.DSN, PreferSimpleProtocol: true}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent), DisableAutomaticPing: true,
	})
	if err != nil {
		return errors.New("旧图盘点无法建立数据库连接")
	}
	sqlDB, err := db.DB()
	if err != nil {
		return errors.New("旧图盘点无法取得数据库连接")
	}
	defer sqlDB.Close()
	if storageOnly {
		summary, e := imageStorage(ctx, db)
		if e != nil {
			return errors.New("图片容量盘点未完成，请核对权限、时限及表结构")
		}
		return json.NewEncoder(output).Encode(summary)
	}
	var verify func(context.Context, string, string) string
	runtime := settings.Business.Runtime
	if settings.Mode == "whispers" {
		runtime = settings.Whispers
	}
	if runtime.Tencent.Enabled {
		client, err := openObjectGateway(runtime, (8<<20)+1, zap.NewNop())
		if err != nil {
			return errors.New("旧图盘点无法初始化 COS 客户端")
		}
		defer client.Close()
		validator, ok := client.(interface {
			VerifyStoredObject(context.Context, string, string) string
		})
		if !ok {
			return errors.New("旧图盘点的对象客户端不支持存储校验")
		}
		verify = validator.VerifyStoredObject
	}
	report, err := loadImageInventory(ctx, db)
	if err != nil {
		return errors.New("旧图盘点无法读取数据库快照，请核对权限及表结构")
	}
	complete := checkInventoryObjects(ctx, &report, verify)
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return errors.New("旧图盘点无法输出报告")
	}
	if !complete {
		return errors.New("旧图盘点存在未验证或异常对象，请查看报告中的 object_checks")
	}
	return nil
}

func loadImageInventory(ctx context.Context, db *gorm.DB) (imageInventoryReport, error) {
	report := imageInventoryReport{Images: []imageInventoryRow{}, States: map[string]int{}, ObjectChecks: map[string]int{}}
	// 先取数据库一致性快照，再访问 COS，避免把对象读取耗时计入数据库事务。
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Raw(`WITH objects AS (
			SELECT 'wish' AS kind, i.id, i.scan_state, i.byte_size, i.object_key, i.object_version,
				i.removed_at, i.cleanup_started_at, i.installed_at, i.upload_cipher IS NOT NULL AS upload_reserved, i.upload_until,
				(SELECT count(*) FROM public.wish_version_images r WHERE r.image_id=i.id) AS version_references
			FROM public.wish_images i
			UNION ALL
			SELECT 'whisper', i.id, i.scan_state, i.byte_size, i.object_key, i.object_version,
				i.removed_at, i.cleanup_started_at, i.installed_at, i.upload_cipher IS NOT NULL, i.upload_until,
				(SELECT count(*) FROM public.whisper_version_images r WHERE r.image_id=i.id)
			FROM public.whisper_images i
		)
		SELECT kind, id, scan_state, byte_size, object_key, object_version, version_references, upload_reserved,
			COALESCE(upload_until > CURRENT_TIMESTAMP, false) AS upload_active,
			CASE WHEN removed_at IS NOT NULL THEN 'removed'
			     WHEN cleanup_started_at IS NOT NULL THEN 'cleanup'
			     WHEN installed_at IS NOT NULL THEN 'installed'
			     ELSE 'uninstalled' END AS state
		FROM objects ORDER BY kind, id`).Scan(&report.Images).Error; err != nil {
			return err
		}
		if err := tx.Table("public.random_profile_images").Where("png IS NOT NULL").Count(&report.RandomProfileImages).Error; err != nil {
			return err
		}
		return tx.Table("public.resource_submission_qr").Where("png IS NOT NULL").Count(&report.SubmissionQRImages).Error
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return report, err
}

func checkInventoryObjects(ctx context.Context, report *imageInventoryReport, verify func(context.Context, string, string) string) bool {
	complete := true
	for i := range report.Images {
		row := &report.Images[i]
		report.States[row.State]++
		result := "not_applicable"
		if row.State == "installed" {
			switch {
			case row.ObjectKey != row.Kind+"-images/"+row.ID && row.ObjectKey != imageinput.ContentObjectKey(row.Kind, row.ID):
				result = "invalid_metadata"
			case verify == nil || ctx.Err() != nil:
				result = "not_checked"
			default:
				result = verify(ctx, row.ObjectKey, row.ObjectVersion)
			}
			complete = complete && result == "verified"
		}
		row.ObjectCheck = result
		report.ObjectChecks[result]++
	}
	return complete && ctx.Err() == nil
}

// imageStorageRow 各类按实际引用和保留载荷分别计数。表含大字段，关系总量已包含索引。
type imageStorageRow struct {
	Kind           string `json:"kind"`
	Rows           int64  `json:"rows"`
	PayloadBytes   int64  `json:"database_payload_bytes"`
	OriginalBytes  int64  `json:"original_bytes"`
	PreviewBytes   int64  `json:"preview_bytes"`
	ThumbnailBytes int64  `json:"thumbnail_bytes"`
	ObjectRefs     int64  `json:"original_references"`
	VariantRefs    int64  `json:"variant_references"`
	RollbackRows   int64  `json:"retained_png_with_reference"`
	TableBytes     int64  `json:"table_with_toast_bytes"`
	IndexBytes     int64  `json:"index_bytes"`
	TotalBytes     int64  `json:"total_relation_bytes"`
}

// imageStorage 仅在库内聚合，不拉取图片、标识及对象键，不需要 COS 凭据。
func imageStorage(ctx context.Context, db *gorm.DB) ([]imageStorageRow, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var rows []imageStorageRow
	e := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return tx.Raw(`WITH assets(kind,rel,n,original,preview,thumbnail,refs,variants,retained) AS (
 SELECT 'guide','public.community_guide_images'::regclass,count(*),sum(octet_length(original)),sum(octet_length(preview)),sum(octet_length(thumbnail)),0,0,0 FROM public.community_guide_images
 UNION ALL SELECT 'avatar','public.random_profile_images'::regclass,count(*),sum(octet_length(png)),0,0,count(*) FILTER(WHERE object_version<>''),0,count(*) FILTER(WHERE object_version<>'' AND png IS NOT NULL) FROM public.random_profile_images
 UNION ALL SELECT 'qr','public.resource_submission_qr'::regclass,count(*),sum(octet_length(png)),0,0,count(*) FILTER(WHERE object_version<>''),0,count(*) FILTER(WHERE object_version<>'' AND png IS NOT NULL) FROM public.resource_submission_qr
 UNION ALL SELECT 'wish','public.wish_images'::regclass,count(*),0,0,0,count(*) FILTER(WHERE object_version<>''),count(*) FILTER(WHERE preview_version<>'')+count(*) FILTER(WHERE thumbnail_version<>''),0 FROM public.wish_images
 UNION ALL SELECT 'whisper','public.whisper_images'::regclass,count(*),0,0,0,count(*) FILTER(WHERE object_version<>''),count(*) FILTER(WHERE preview_version<>'')+count(*) FILTER(WHERE thumbnail_version<>''),0 FROM public.whisper_images
 ) SELECT kind,n AS rows,coalesce(original,0) AS original_bytes,coalesce(preview,0) AS preview_bytes,coalesce(thumbnail,0) AS thumbnail_bytes,
 coalesce(original,0)+coalesce(preview,0)+coalesce(thumbnail,0) AS payload_bytes,
 refs AS object_refs,variants AS variant_refs,retained AS rollback_rows,
 pg_table_size(rel) AS table_bytes,pg_indexes_size(rel) AS index_bytes,pg_total_relation_size(rel) AS total_bytes FROM assets ORDER BY kind`).Scan(&rows).Error
	}, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	return rows, e
}
