package migration

import (
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// modelSchemas 仅解析实体映射，绝不通过 ORM 推导或执行 DDL。
func modelSchemas(tx *gorm.DB, models []any) ([]*schema.Schema, error) {
	out := make([]*schema.Schema, 0, len(models))
	for _, model := range models {
		stmt := &gorm.Statement{DB: tx}
		if err := stmt.Parse(model); err != nil {
			return nil, fmt.Errorf("实体映射解析失败：%w", err)
		}
		out = append(out, stmt.Schema)
	}
	return out, nil
}

// validateModelColumns 拒绝缺表或缺字段的漂移，不以重跑 up 静默修复现场。
// 类型、约束、默认值与索引由版本 SQL 定义，并在原生集成中验证。
func validateModelColumns(tx *gorm.DB, models []any) error {
	return validateColumnsAt(tx, models, false)
}

func validateColumnsAt(tx *gorm.DB, models []any, beforeRetry bool) error {
	schemas, err := modelSchemas(tx, models)
	if err != nil {
		return err
	}
	var columns []struct{ TableName, ColumnName string }
	if err := tx.Raw(`SELECT n.nspname||'.'||c.relname AS table_name,a.attname AS column_name
 FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid
 WHERE n.nspname IN ('public','evidence') AND c.relkind IN ('r','p')
 AND a.attnum>0 AND NOT a.attisdropped`).Scan(&columns).Error; err != nil {
		return fmt.Errorf("数据库结构读取失败：%w", err)
	}
	actual := map[string]map[string]bool{}
	for _, column := range columns {
		if actual[column.TableName] == nil {
			actual[column.TableName] = map[string]bool{}
		}
		actual[column.TableName][column.ColumnName] = true
	}
	for _, model := range schemas {
		if model.Table == "public.task_box_entries" && !beforeRetry {
			if err := CheckScreeningSchema(tx); err != nil {
				return err
			}
		}
		for _, field := range model.Fields {
			if beforeRetry && model.Table == "public.task_box_entries" &&
				(field.DBName == "screen_attempts" || field.DBName == "screen_next_at" || field.DBName == "screen_attention") {
				if actual[model.Table][field.DBName] {
					return fmt.Errorf("待迁移字段已存在")
				}
				continue
			}
			if field.DBName != "" && !actual[model.Table][field.DBName] {
				return fmt.Errorf("数据库结构与版本不符，缺少字段 %s.%s；须通过版本 SQL 修复", model.Table, field.DBName)
			}
		}
	}
	return nil
}

// CheckScreeningSchema 供启动和迁移共用。默认进入人工关注或允许空值会使正常投稿永远无法领取。
func CheckScreeningSchema(tx *gorm.DB) error {
	var ready bool
	err := tx.Raw(`SELECT count(*)=3 FROM pg_catalog.pg_attribute a
 LEFT JOIN pg_catalog.pg_attrdef d ON d.adrelid=a.attrelid AND d.adnum=a.attnum
 WHERE a.attrelid=to_regclass('public.task_box_entries') AND NOT a.attisdropped
 AND a.attgenerated='' AND a.attidentity='' AND (
 (a.attname='screen_attempts' AND a.atttypid='integer'::regtype AND a.attnotnull AND pg_get_expr(d.adbin,d.adrelid)='0')
 OR (a.attname='screen_attention' AND a.atttypid='boolean'::regtype AND a.attnotnull AND pg_get_expr(d.adbin,d.adrelid)='false')
 OR (a.attname='screen_next_at' AND a.atttypid='timestamptz'::regtype AND NOT a.attnotnull AND d.oid IS NULL))`).Scan(&ready).Error
	if err != nil {
		return fmt.Errorf("筛查字段读取失败：%w", err)
	}
	if !ready {
		return fmt.Errorf("筛查重试字段与版本不符")
	}
	return nil
}

// guardRollback 对全部已存在的业务表先锁后验，兼容只应用部分历史版本的库。
// 带初始化数据的表只允许原始未使用状态；迁移账本不属于业务数据。
func guardRollback(tx *gorm.DB) error {
	schemas, err := modelSchemas(tx, businessModels())
	if err != nil {
		return err
	}
	var existing []struct {
		TableName string
		Forced    bool
	}
	if err := tx.Raw(`SELECT n.nspname||'.'||c.relname AS table_name,c.relforcerowsecurity AS forced FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname IN ('public','evidence') AND c.relkind IN ('r','p')`).Scan(&existing).Error; err != nil {
		return fmt.Errorf("回退表目录读取失败：%w", err)
	}
	known := map[string]bool{}
	forced := map[string]bool{}
	for _, table := range existing {
		known[table.TableName] = true
		forced[table.TableName] = table.Forced
	}
	var tables []string
	for _, model := range schemas {
		if model.Table != "public.schema_migrations" && known[model.Table] {
			tables = append(tables, model.Table)
		}
	}
	sort.Strings(tables)
	if len(tables) == 0 {
		return nil
	}
	quoted := make([]string, len(tables))
	for i, table := range tables {
		quoted[i] = tx.Statement.Quote(clause.Table{Name: table})
	}
	// 发布表未授予整表更新权限。仅整体回退事务在排他锁前临时授权，成功即删表，失败随事务回滚。
	if known["public.share_config_releases"] {
		if err := tx.Exec("GRANT UPDATE ON public.share_config_releases TO CURRENT_USER").Error; err != nil {
			return fmt.Errorf("回退分享发布表锁授权失败：%w", err)
		}
	}
	if err := tx.Exec("LOCK TABLE " + strings.Join(quoted, ", ") + " IN ACCESS EXCLUSIVE MODE").Error; err != nil {
		return fmt.Errorf("回退保护锁定失败：%w", err)
	}
	// 表所有者在排他锁内临时取消 FORCE，避免 RLS 把非空表伪装为空表。
	// 失败则事务恢复原设置；检查通过后也恢复 FORCE，再执行版本回退。
	if err := tx.Exec("SET LOCAL row_security = off").Error; err != nil {
		return err
	}
	for i, table := range tables {
		if forced[table] {
			if err := tx.Exec("ALTER TABLE " + quoted[i] + " NO FORCE ROW LEVEL SECURITY").Error; err != nil {
				return fmt.Errorf("回退保护需要表所有权：%w", err)
			}
		}
		predicate := "true"
		switch table {
		case "public.resource_categories":
			predicate = "version <> 1 OR id NOT BETWEEN '38a00000-0000-4000-8000-000000000001' AND '38a00000-0000-4000-8000-000000000009'"
		case "public.learning_entries":
			predicate = "version <> 1 OR id NOT BETWEEN '38b00000-0000-4000-8000-000000000001' AND '38b00000-0000-4000-8000-000000000010'"
		case "public.learning_entry_categories":
			// 运营调整映射与入口版本同事务；初始关联只引用内置 ID。
			predicate = "entry_id NOT BETWEEN '38b00000-0000-4000-8000-000000000001' AND '38b00000-0000-4000-8000-000000000010' OR category_id NOT BETWEEN '38a00000-0000-4000-8000-000000000001' AND '38a00000-0000-4000-8000-000000000009'"
		case "public.display_dictionaries":
			predicate = "version NOT IN (1,2)"
		case "public.display_dictionary_items":
			predicate = "version <> 1 AND NOT (version=2 AND type='resource_feedback' AND code='valid' AND label='有效')"
		case "public.content_publishing_policy":
			predicate = "version <> 1 OR NOT whisper_requires_verification OR NOT wish_requires_verification OR comment_requires_verification OR COALESCE((to_jsonb(content_publishing_policy)->>'guide_requires_verification')::boolean,false)"
		case "public.community_guide_recommendation_settings":
			predicate = "id<>1 OR version<>1 OR display_count<>3"
		case "public.community_banner_assets":
			predicate = "version<>1 OR deleted OR id NOT IN ('59a00000-0000-4000-8000-000000000001','59a00000-0000-4000-8000-000000000002','59a00000-0000-4000-8000-000000000003')"
		case "public.community_banner_asset_images":
			predicate = "object_key IS NOT NULL OR id NOT IN ('pavilion','koi','home-hero-original')"
		case "public.share_config_state":
			predicate = "draft_version<>1 OR live_revision IS NOT NULL"
		case "public.community_home_heroes":
			predicate = "version<>1 OR image_asset_id IS NOT NULL"
		case "public.anonymous_code_watermark":
			predicate = "id<>1 OR generation<>0"
		case "public.interaction_block_policy":
			predicate = "opaque_enabled OR switched_at IS NOT NULL"
		case "public.module_guides":
			predicate = "version <> 1 OR modules <> '[]'::jsonb OR published_version <> 0 OR published_modules <> '[]'::jsonb"
		case "public.wordlist_heads":
			predicate = "version <> 1 OR effective_id IS NOT NULL"
		case "public.random_profile_images":
			predicate = "id NOT BETWEEN '35a00000-0000-4000-8000-000000000001' AND '35a00000-0000-4000-8000-000000000004'"
		case "public.random_profile_avatars":
			predicate = "version <> 1 OR NOT enabled OR id NOT BETWEEN '35b00000-0000-4000-8000-000000000001' AND '35b00000-0000-4000-8000-000000000004'"
		case "public.random_profile_words":
			predicate = "version <> 1 OR NOT enabled OR id NOT BETWEEN '35c00000-0000-4000-8000-000000000001' AND '35c00000-0000-4000-8000-000000000008'"
		}
		var populated bool
		if err := tx.Raw("SELECT EXISTS(SELECT 1 FROM " + quoted[i] + " WHERE " + predicate + ")").Scan(&populated).Error; err != nil {
			return fmt.Errorf("回退数据检查失败：%w", err)
		}
		if populated {
			return fmt.Errorf("业务表 %s 非空或已启用，拒绝整体回退", table)
		}
	}
	for i, table := range tables {
		if forced[table] {
			if err := tx.Exec("ALTER TABLE " + quoted[i] + " FORCE ROW LEVEL SECURITY").Error; err != nil {
				return fmt.Errorf("回退保护恢复行安全失败：%w", err)
			}
		}
	}
	// 空库检查已在排他锁内完成，恢复行安全设置供包含只读断言的版本回退执行。
	if err := tx.Exec("SET LOCAL row_security = on").Error; err != nil {
		return err
	}
	return nil
}
