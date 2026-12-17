package app

import (
	"context"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/modules/care"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
)

type runtimeCatalog struct {
	cfg RuntimeSettings
	db  *gorm.DB
}

// Load 每次读取当前资源快照，版本和可用性由领域投影再次判断。
func (c runtimeCatalog) Load(ctx context.Context) (whisper.CatalogSnapshot, error) {
	return c.LoadWithDB(ctx, c.db)
}

// LoadWithDB 在调用方的快照内读取举报类型，避免持有事务时再借连接。
func (c runtimeCatalog) LoadWithDB(ctx context.Context, db *gorm.DB) (whisper.CatalogSnapshot, error) {
	r, e := loadResources(ctx, c.cfg)
	if e != nil {
		return r.Catalog, e
	}
	// 公共目录不含收件人或卡片文案，单独不可用时不影响其他字典。
	published, readErr := care.Latest(ctx, db)
	if readErr != nil {
		r.Catalog.Help = whisper.HelpDirectory{State: "unavailable", Status: "unavailable", Items: []whisper.HelpItem{}}
	} else if published.Version > 0 {
		r.Catalog.Help = careDirectory(published)
		if len(published.Channels) == 0 {
			r.Catalog.Help = whisper.HelpDirectory{State: "empty", Status: "unavailable", Items: []whisper.HelpItem{}}
		}
	} else if r.Catalog.Help.Status != "ready" && len(r.Catalog.Help.Items) == 0 {
		r.Catalog.Help.State = "unconfigured"
		if r.Catalog.Help.Version != nil {
			r.Catalog.Help.State = "empty"
		}
	}
	// 举报类型以数据库发布状态为权威；资源文件中的旧字段仅为配置兼容保留。
	var rows []entity.ReportType
	if e = db.WithContext(ctx).Where("published AND scope=?", entity.GeneralReportScope).Order("sort_order,code").Find(&rows).Error; e != nil {
		return r.Catalog, e
	}
	r.Catalog.Reports = make([]whisper.Item, 0, len(rows))
	for _, row := range rows {
		r.Catalog.Reports = append(r.Catalog.Reports, whisper.Item{Code: row.Code, Label: row.Label})
	}
	return r.Catalog, nil
}

func loadResources(ctx context.Context, cfg RuntimeSettings) (ResourcesFile, error) {
	if !cfg.LocalTest {
		return readResources(ctx, cfg.ResourcesFile)
	}
	if e := ctx.Err(); e != nil {
		return ResourcesFile{}, e
	}
	if cfg.ResourcesFile != "" {
		return readResources(ctx, cfg.ResourcesFile)
	}
	r := ResourcesFile{
		Version: "local-business-v1",
		Catalog: whisper.CatalogSnapshot{
			Grades:  whisper.Dictionary{Items: []whisper.Item{}},
			Reports: []whisper.Item{},
			Help:    whisper.HelpDirectory{Status: "unavailable", Items: []whisper.HelpItem{}},
		},
	}
	return r, nil
}
