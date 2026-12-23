package collectionevent

import (
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// ShareHistoryItem 返回一个已发布快照和可比对的变更字段，不返回审计中的草稿。
type ShareHistoryItem struct {
	Revision       int64       `json:"revision"`
	PublishedAt    time.Time   `json:"published_at"`
	Operator       string      `json:"operator"`
	Reason         string      `json:"reason"`
	SourceRevision *int64      `json:"source_revision,omitempty"`
	Restorable     bool        `json:"restorable"`
	AssetValid     bool        `json:"asset_valid"`
	Config         ShareConfig `json:"config"`
	ChangedFields  []string    `json:"changed_fields"`
}

type shareHistoryRow struct {
	Revision       int64
	PublishedAt    time.Time
	ActionID       string
	Operator       string
	Reason         string
	SourceRevision *int64
	LiveRevision   int64
	AssetValid     bool
	Config         json.RawMessage
	ChangedFields  json.RawMessage
}

func shareHistoryQuery(db *gorm.DB) *gorm.DB {
	return db.Table("public.share_config_releases AS r").
		Select(`r.revision, r.published_at, r.action_id, r.config, r.source_revision, s.live_revision,
            coalesce(u.login_name,'管理员') AS operator, a.after->>'reason' AS reason,
            a.after->'changed_fields' AS changed_fields, (r.image_asset_id IS NULL OR b.deleted IS FALSE) AS asset_valid`).
		Joins("JOIN public.share_config_state s ON s.id=?", shareConfigID).
		Joins("JOIN public.collection_configuration_actions a ON a.id=r.action_id AND a.target_kind='share_config' AND a.target_id=s.id").
		Joins("JOIN public.admin_accounts u ON u.id=a.admin_id").
		Joins("LEFT JOIN public.community_banner_asset_images i ON i.id=r.image_asset_id").
		Joins("LEFT JOIN public.community_banner_assets b ON b.id=i.asset_id")
}

func (row shareHistoryRow) item() (item ShareHistoryItem, err error) {
	item = ShareHistoryItem{
		Revision: row.Revision, PublishedAt: row.PublishedAt, Operator: row.Operator, Reason: row.Reason,
		SourceRevision: row.SourceRevision, AssetValid: row.AssetValid,
		Restorable: row.AssetValid && row.Revision < row.LiveRevision,
	}
	item.Config, err = storedShareConfig(row.Config)
	if err == nil {
		err = json.Unmarshal(row.ChangedFields, &item.ChangedFields)
	}
	return item, err
}

// ShareHistory 按发布版号倒序分页，游标与当前管理员及查询范围绑定。
func (s *Service) ShareHistory(ctx context.Context, token, next string, limit int) (out Page[ShareHistoryItem], err error) {
	if limit < 1 || limit > 50 {
		return out, command.ErrInvalid
	}
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		actor, _, err := shareViewer(ctx, db, token)
		if err != nil {
			return err
		}
		scope := "share-config-history:" + actor.ID
		query := shareHistoryQuery(db)
		if next != "" {
			position, err := s.decodeCursor(next, scope)
			if err != nil {
				return err
			}
			query = query.Where("r.revision < (SELECT revision FROM public.share_config_releases WHERE action_id=?)", position.ID)
		}
		var rows []shareHistoryRow
		if err := query.Order("r.revision DESC").Limit(limit + 1).Scan(&rows).Error; err != nil {
			return err
		}
		out.Items = make([]ShareHistoryItem, 0, min(limit, len(rows)))
		for i, row := range rows {
			if i == limit {
				tail := rows[i-1]
				out.NextCursor = s.encodeCursor(cursor{Scope: scope, ID: tail.ActionID, At: tail.PublishedAt})
				break
			}
			item, err := row.item()
			if err != nil {
				return err
			}
			out.Items = append(out.Items, item)
		}
		return nil
	})
	return
}

// ShareHistoryDetail 比列表多核验存储对象实际可读性，真正回滚仍会重验。
func (s *Service) ShareHistoryDetail(ctx context.Context, token string, revision int64) (out ShareHistoryItem, err error) {
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if _, _, err := shareViewer(ctx, db, token); err != nil {
			return err
		}
		var row shareHistoryRow
		if err := shareHistoryQuery(db).Where("r.revision=?", revision).Take(&row).Error; err != nil {
			return dbError(err)
		}
		var err error
		out, err = row.item()
		return err
	})
	if err == nil && out.AssetValid && !s.shareAssetValid(ctx, out.Config.Hero) {
		out.AssetValid, out.Restorable = false, false
	}
	return out, err
}
