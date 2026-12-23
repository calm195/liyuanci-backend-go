package collectionevent

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
)

// ShareWrite 保存草稿时传完整配置，发布和回滚只接受版本及原因。
type ShareWrite struct {
	ExpectedVersion  int64        `json:"expected_version"`
	ExpectedRevision int64        `json:"expected_revision"`
	Config           *ShareConfig `json:"config,omitempty"`
	RebaseFrom       *int64       `json:"rebase_from,omitempty"`
	Reason           string       `json:"reason,omitempty"`
	SourceRevision   int64        `json:"source_revision,omitempty"`
}

// UnmarshalJSON 拒绝版本缺省和不完整配置，保留首次发布时的显式零版本。
func (in *ShareWrite) UnmarshalJSON(raw []byte) error {
	type wire ShareWrite
	var value wire
	if err := exactShareJSON(raw, &value); err != nil {
		return err
	}
	*in = ShareWrite(value)
	return nil
}

// ShareWriteResult 记录提交当时的版本，重放不借用后续发布结果。
type ShareWriteResult struct {
	Action         string `json:"action"`
	DraftVersion   int64  `json:"draft_version"`
	Revision       int64  `json:"revision"`
	BaseRevision   int64  `json:"base_revision"`
	Stale          bool   `json:"stale"`
	SourceRevision int64  `json:"source_revision,omitempty"`
}

type shareState struct {
	version, revision, base int64
	draft, published        ShareConfig
}

func shareRelease(db *gorm.DB, revision int64) (ShareConfig, error) {
	if revision == 0 {
		return defaultShareConfig(), nil
	}
	var row entity.ShareConfigRelease
	if err := db.Where("revision=?", revision).Take(&row).Error; err != nil {
		return ShareConfig{}, dbError(err)
	}
	if row.SchemaVersion != shareSchema {
		return ShareConfig{}, command.ErrUnavailable
	}
	return storedShareConfig(row.Config)
}

func loadShareState(db *gorm.DB, lock bool) (state shareState, err error) {
	lookup := db.Where("id=?", shareConfigID)
	if lock {
		lookup = lookup.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var row entity.ShareConfigState
	if err = lookup.Take(&row).Error; err != nil {
		return state, err
	}
	state.version = row.DraftVersion
	if row.LiveRevision != nil {
		state.revision = *row.LiveRevision
	}
	if row.BaseRevision != nil {
		state.base = *row.BaseRevision
	}
	state.draft, err = storedShareConfig(row.Draft)
	if err != nil {
		return state, err
	}
	state.published, err = shareRelease(db, state.revision)
	return state, err
}

func (in *ShareWrite) validate(action string) error {
	if in.ExpectedVersion < 1 || in.ExpectedRevision < 0 {
		return command.ErrInvalid
	}
	switch action {
	case "save_draft":
		if in.Config == nil || in.Reason != "" || in.SourceRevision != 0 || (in.RebaseFrom != nil && *in.RebaseFrom < 0) {
			return command.ErrInvalid
		}
		config := *in.Config
		config.Sections = slices.Clone(config.Sections)
		in.Config = &config
		return config.normalize()
	case "publish", "rollback":
		if in.Config != nil || in.RebaseFrom != nil || (action == "publish" && in.SourceRevision != 0) ||
			(action == "rollback" && in.SourceRevision <= 0) {
			return command.ErrInvalid
		}
		return (shareText{"reason", &in.Reason, 100}).normalize()
	default:
		return command.ErrInvalid
	}
}

// candidate 在命令回执查找之后执行，两次读取都检查草稿和线上版，避免并发改稿替换待发布数据。
func (in ShareWrite) candidate(ctx context.Context, db *gorm.DB, token, action string, state shareState) (ShareConfig, error) {
	if state.version != in.ExpectedVersion || state.revision != in.ExpectedRevision {
		return ShareConfig{}, command.ErrVersionConflict
	}
	switch action {
	case "save_draft":
		stale := state.base != state.revision
		if stale != (in.RebaseFrom != nil) || (stale && *in.RebaseFrom != state.base) {
			return ShareConfig{}, command.ErrVersionConflict
		}
		// 文案编辑可以保留原绑定，另选素材须独立授权。
		if image := in.Config.Hero.ImageAssetID; image != "" && image != state.draft.Hero.ImageAssetID {
			if _, err := adminauth.AuthorizeCommunity(ctx, db, token, adminauth.ManageHomeBanners); err != nil {
				return ShareConfig{}, err
			}
		}
		return *in.Config, nil
	case "publish":
		if state.base != state.revision {
			return ShareConfig{}, command.ErrVersionConflict
		}
		if state.revision > 0 && len(shareChanges(state.published, state.draft)) == 0 {
			return ShareConfig{}, command.ErrConflict
		}
		return state.draft, nil
	case "rollback":
		if in.SourceRevision >= state.revision {
			return ShareConfig{}, command.ErrConflict
		}
		return shareRelease(db, in.SourceRevision)
	default:
		return ShareConfig{}, command.ErrInvalid
	}
}

func shareChanges(from, to ShareConfig) []string {
	changed := []string{}
	for _, f := range []struct {
		name      string
		different bool
	}{
		{"slogan", from.Slogan != to.Slogan}, {"intro", from.Intro != to.Intro},
		{"home_label", from.HomeLabel != to.HomeLabel}, {"hero", from.Hero != to.Hero},
		{"native_title", from.NativeTitle != to.NativeTitle}, {"native_cover", from.NativeCover != to.NativeCover},
		{"sections", !slices.Equal(from.Sections, to.Sections)}, {"posters", from.Posters != to.Posters},
		{"excerpts", from.Excerpts != to.Excerpts},
	} {
		if f.different {
			changed = append(changed, f.name)
		}
	}
	return changed
}

// reviewShareText 在写事务内使用当前词库，命中时再逐字段定位，避免通常路径反复读取词库。
func (s *Service) reviewShareText(ctx context.Context, db *gorm.DB, config ShareConfig, reason string) (string, error) {
	if s.shareWordlist == nil {
		return "", command.ErrUnavailable
	}
	fields := config.texts()
	if reason != "" {
		fields = append(fields, shareText{"reason", &reason, 100})
	}
	values := make([]string, len(fields))
	for i, f := range fields {
		values[i] = *f.value
	}
	hit, err := s.shareWordlist(ctx, db, values)
	if err != nil || !hit {
		return "", err
	}
	for i, f := range fields {
		hit, err = s.shareWordlist(ctx, db, values[i:i+1])
		if err != nil {
			return "", err
		}
		if hit {
			return f.name, command.ErrContentReview
		}
	}
	return "", command.ErrContentReview
}

func (state shareState) result(action string, source int64) ShareWriteResult {
	return ShareWriteResult{
		Action: action, SourceRevision: source, DraftVersion: state.version, BaseRevision: state.base,
		Revision: state.revision, Stale: state.base != state.revision,
	}
}

func (state shareState) advance(action string, config ShareConfig) shareState {
	if action == "save_draft" {
		state.draft, state.base = config, state.revision
		state.version++
		return state
	}
	// 回滚先切换线上版，保留运营尚未发布的修改及其原基线，待人工比对后重存。
	preserve := action == "rollback" && (state.base != state.revision || len(shareChanges(state.published, state.draft)) != 0)
	state.revision++
	state.published = config
	if !preserve {
		state.draft, state.base = config, state.revision
		state.version++
	}
	return state
}

type shareAudit struct {
	ShareWriteResult
	Draft         ShareConfig `json:"draft"`
	Published     ShareConfig `json:"published"`
	ChangedFields []string    `json:"changed_fields"`
	Reason        string      `json:"reason,omitempty"`
}

func storeShareChange(tx *command.Tx, before shareState, action string, in ShareWrite, config ShareConfig) (string, error) {
	after := before.advance(action, config)
	old := before.published
	if action == "save_draft" {
		old = before.draft
	}
	auditID, err := appendConfigurationAudit(tx, "share_config", shareConfigID,
		shareAudit{ShareWriteResult: before.result(action, in.SourceRevision), Draft: before.draft, Published: before.published},
		shareAudit{ShareWriteResult: after.result(action, in.SourceRevision), Draft: after.draft, Published: after.published,
			ChangedFields: shareChanges(old, config), Reason: in.Reason})
	if err != nil {
		return "", err
	}
	// 审计、发布快照、状态指针和命令回执使用同一事务，引用顺序与外键一致。
	if action != "save_draft" {
		raw, err := json.Marshal(config)
		if err != nil {
			return "", err
		}
		release := entity.ShareConfigRelease{
			Revision: after.revision, SchemaVersion: shareSchema, Config: raw, PublishedAt: tx.Now(), ActionID: auditID,
		}
		if action == "rollback" {
			release.SourceRevision = &in.SourceRevision
		}
		if err = tx.DB().Create(&release).Error; err != nil {
			return "", err
		}
	}
	draft, err := json.Marshal(after.draft)
	if err != nil {
		return "", err
	}
	row := entity.ShareConfigState{ID: shareConfigID, Draft: draft, DraftVersion: after.version, UpdatedAt: tx.Now()}
	if after.base != 0 {
		row.BaseRevision = &after.base
	}
	if after.revision != 0 {
		row.LiveRevision = &after.revision
	}
	err = tx.DB().Model(&row).Select("draft", "draft_version", "updated_at", "base_revision", "live_revision").Updates(&row).Error
	return auditID, err
}

func shareCommand(token, action string, out *ShareWriteResult) command.Definition {
	d := command.Definition{
		Kind: "collection.share_config." + action, ActorKind: "admin", RetainReceipt: true,
		Method: "POST", ResourcePath: "/api/v1/admin/share-config/" + action, AllowedRoles: []string{"super_admin"},
		Discover: func(context.Context, *gorm.DB, command.Subject) (command.Discovery, error) {
			return command.Discovery{}, nil
		},
		Authorize: func(context.Context, *command.Tx) error { return nil },
		Resolve: func(_ context.Context, tx *command.Tx, id string) error {
			var row entity.CollectionConfigurationAction
			if err := tx.DB().Select("after").Where("id=? AND target_kind=? AND target_id=? AND admin_id=?",
				id, "share_config", shareConfigID, tx.Actor().ID).Take(&row).Error; err != nil {
				return err
			}
			return json.Unmarshal(row.After, out)
		},
	}
	if action == "save_draft" {
		d.Method, d.ResourcePath, d.AllowedRoles = "PUT", "/api/v1/admin/share-config/draft", nil
		d.AdminPermission = func(ctx context.Context, tx *command.Tx) error {
			_, err := adminauth.AuthorizeCommunity(ctx, tx.DB(), token, adminauth.ManageShareConfiguration)
			return err
		}
	}
	return d
}

// ChangeShareConfig 统一处理保存、发布和回滚。旧回执优先于版本、词库和对象预检。
func (s *Service) ChangeShareConfig(ctx context.Context, token, key, rid, action string, in ShareWrite) (out ShareWriteResult, err error) {
	input := command.Input{Token: token, IdempotencyKey: key, RequestID: rid, Request: in}
	if err = in.validate(action); err != nil {
		return out, err
	}
	d := shareCommand(token, action, &out)
	var prepared entity.CommunityBannerAssetImage
	var preparationError error
	var selected ShareConfig
	var rejected string
	ready := false
	d.Apply = func(ctx context.Context, tx *command.Tx) (string, error) {
		db := tx.DB().WithContext(ctx)
		if ready && selected.Hero.ImageAssetID != "" {
			if err := confirmAsset(db, selected.Hero.ImageAssetID, prepared, preparationError); err != nil {
				return "", err
			}
		}
		state, err := loadShareState(db, ready)
		if err != nil {
			return "", err
		}
		candidate, err := in.candidate(ctx, db, token, action, state)
		if err != nil {
			return "", err
		}
		if !ready {
			selected = candidate
			return "", command.ErrPreparationRequired
		}
		if len(shareChanges(selected, candidate)) != 0 {
			return "", command.ErrVersionConflict
		}
		rejected, err = s.reviewShareText(ctx, db, candidate, in.Reason)
		if err != nil {
			return "", err
		}
		return storeShareChange(tx, state, action, in, candidate)
	}
	if _, err = s.engine.Execute(ctx, d, input); !errors.Is(err, command.ErrPreparationRequired) {
		return out, err
	}
	// 对象读取不占数据库事务。预检失败也重新授权并查询回执，允许并发同键请求核实已提交结果。
	if id := selected.Hero.ImageAssetID; id != "" {
		prepared, preparationError = s.prepareAsset(ctx, s.db.WithContext(ctx), id)
	}
	ready = true
	_, err = s.engine.Execute(ctx, d, input)
	if rejected != "" && errors.Is(err, command.ErrContentReview) {
		err = &ShareFieldError{Field: rejected, Err: err}
	}
	return out, err
}
