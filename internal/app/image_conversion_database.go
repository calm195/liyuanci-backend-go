package app

import (
	"context"
	"database/sql"
	"errors"

	"gorm.io/gorm"
)

type imageConversionRow struct {
	Entry            imageConversionEntry `gorm:"embedded"`
	CurrentKey       string
	CurrentVersion   string
	CurrentThumbnail string
	CurrentPreview   string
}

type imageConversionTable struct {
	kind  string
	table string
}

func imageConversionTables() []imageConversionTable {
	return []imageConversionTable{
		{"wish", "public.wish_images"},
		{"whisper", "public.whisper_images"},
		{"random_avatar", "public.random_profile_images"},
		{"submission_qr", "public.resource_submission_qr"},
	}
}

func imageConversionTableName(kind string) string {
	for _, table := range imageConversionTables() {
		if table.kind == kind {
			return table.table
		}
	}
	return ""
}

func loadImageConversionSnapshot(ctx context.Context, db *gorm.DB) (out []imageConversionRow, err error) {
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		out, err = loadImageConversionRows(tx)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return out, err
}

// loadImageConversionRows 用稳定顺序读取每张图片的存储状态。原图逐张读取，快照中只保留摘要和大小。
func loadImageConversionRows(db *gorm.DB) ([]imageConversionRow, error) {
	images := make([]imageConversionRow, 0)
	for _, table := range imageConversionTables() {
		query := db.Table(table.table).Order("id")
		columns := "id::text AS id, object_key AS current_key, object_version AS current_version"
		switch table.kind {
		case "wish", "whisper":
			columns += ", byte_size, width, height, owner_id IS NOT NULL AS owner_present, thumbnail_version AS current_thumbnail, preview_version AS current_preview"
			query = query.Where("installed_at IS NOT NULL AND removed_at IS NULL AND cleanup_started_at IS NULL")
		default:
			columns += ", COALESCE(encode(sha256(png), 'hex'), '') AS legacy_version, COALESCE(octet_length(png), 0) AS byte_size"
			if table.kind == "submission_qr" {
				columns += ", version AS revision"
			}
		}
		var rows []imageConversionRow
		if err := query.Select(columns).Scan(&rows).Error; err != nil {
			return nil, errors.New("无法读取待转换图片，请核对数据库权限和迁移结构")
		}
		for i := range rows {
			rows[i].Entry.Kind = table.kind
		}
		images = append(images, rows...)
	}
	return images, nil
}

// planImageConversion 只接受旧格式完整快照；目标键由方案固定，避免重复准备写出多份副本。
func planImageConversion(rows []imageConversionRow, target string) (imageConversionManifest, error) {
	manifest := imageConversionManifest{Version: 1, Target: target, Images: make([]imageConversionEntry, 0, len(rows))}
	for _, row := range rows {
		image := row.Entry
		if row.CurrentKey != image.legacyKey() || row.CurrentThumbnail != "" || row.CurrentPreview != "" ||
			!image.contentImage() && row.CurrentVersion != "" {
			return manifest, errors.New("已有图片使用新格式，请核对既有迁移清单")
		}
		if image.contentImage() {
			image.LegacyVersion = row.CurrentVersion
		}
		manifest.Images = append(manifest.Images, image)
	}
	return manifest, manifest.validate(target)
}

type imageConversionReferenceState string

const (
	imageReferencesOld imageConversionReferenceState = "legacy"
	imageReferencesNew imageConversionReferenceState = "converted"
)

// imageConversionReferences 核对全量集合及每条仍存活的当前引用，确保快速回退不复活已清理图片。
func imageConversionReferences(rows []imageConversionRow, manifest imageConversionManifest) (imageConversionReferenceState, error) {
	if len(rows) != len(manifest.Images) {
		return "", errors.New("图片集合已变化，需核对新增、删除和回收记录")
	}
	legacy, converted := true, manifest.Prepared
	for index, row := range rows {
		image := manifest.Images[index]
		record := row.Entry
		if record.Kind != image.Kind || record.ID != image.ID || record.Revision != image.Revision ||
			record.Width != image.Width || record.Height != image.Height || record.ByteSize != image.ByteSize ||
			record.OwnerPresent != image.OwnerPresent ||
			!image.contentImage() && record.LegacyVersion != image.LegacyVersion {
			return "", errors.New("图片元数据或发布版本已变化，请重新核对迁移清单")
		}
		expectedLegacyVersion := ""
		if image.contentImage() {
			expectedLegacyVersion = image.LegacyVersion
		}
		legacy = legacy && row.CurrentKey == image.legacyKey() && row.CurrentVersion == expectedLegacyVersion &&
			row.CurrentThumbnail == "" && row.CurrentPreview == ""
		converted = converted && row.CurrentKey == image.newKey() && row.CurrentVersion == image.ObjectVersion &&
			row.CurrentThumbnail == image.ThumbnailVersion && row.CurrentPreview == image.PreviewVersion
	}
	if legacy {
		return imageReferencesOld, nil
	}
	if converted {
		return imageReferencesNew, nil
	}
	return "", errors.New("图片对象引用已变化，请核对清单与数据库")
}

func lockImageConversionTables(tx *gorm.DB) error {
	// 停写后要求立即取得锁，避免调用方误把排队等待当作已完成切换。
	err := tx.Exec("LOCK TABLE public.wish_images, public.whisper_images, public.random_profile_images, public.resource_submission_qr IN SHARE ROW EXCLUSIVE MODE NOWAIT").Error
	if err != nil {
		return errors.New("图片表存在并发写入，请先确认维护窗口内已停写")
	}
	return nil
}

func checkImageConversionWork(db *gorm.DB) error {
	for _, table := range imageConversionTables()[:2] {
		var active bool
		err := db.Raw(`SELECT EXISTS (SELECT 1 FROM ` + table.table + ` WHERE removed_at IS NULL AND (
			upload_until > statement_timestamp() OR cleanup_started_at IS NOT NULL
			OR (installed_at IS NULL AND object_key LIKE '%/original')
		))`).Scan(&active).Error
		if err != nil {
			return errors.New("无法核对图片上传和清理任务")
		}
		if active {
			return errors.New("存在未收口的上传预约或清理任务")
		}
	}
	return nil
}

func updateImageConversionReference(tx *gorm.DB, image imageConversionEntry, rollback bool) error {
	key, version := image.newKey(), image.ObjectVersion
	thumb, preview := image.ThumbnailVersion, image.PreviewVersion
	if rollback {
		key, version, thumb, preview = image.legacyKey(), "", "", ""
		if image.contentImage() {
			version = image.LegacyVersion
		}
	}
	updates := map[string]any{"object_key": key, "object_version": version}
	if image.contentImage() {
		updates["thumbnail_version"] = thumb
		updates["preview_version"] = preview
	}
	table := imageConversionTableName(image.Kind)
	result := tx.Table(table).Where("id = ?", image.ID).Updates(updates)
	if result.Error != nil || result.RowsAffected != 1 {
		return errors.New("无法原子更新图片对象引用")
	}
	return nil
}
