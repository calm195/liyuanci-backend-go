package collectionevent

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
)

const (
	shareConfigID = "77000000-0000-4000-8000-000000000001"
	shareSchema   = 1
)

// SetShareWordlistCheck 在注册前装配运营文本词库，未装配时不允许写入。
func (s *Service) SetShareWordlistCheck(check func(context.Context, *gorm.DB, []string) (bool, error)) {
	s.shareWordlist = check
}

// ShareHero 仅允许内置图或素材库中已审图片的固定版本。
type ShareHero struct {
	Builtin      string `json:"builtin,omitempty"`
	ImageAssetID string `json:"image_asset_id,omitempty"`
}

// ShareSection 使用固定栏目键，不接受客户端提交的目标地址。
type ShareSection struct {
	Key         string `json:"key"`
	Enabled     bool   `json:"enabled"`
	Description string `json:"description,omitempty"`
}

// SharePosters 只管控各场景新海报的生成。
type SharePosters struct {
	Brand   bool `json:"brand"`
	Wish    bool `json:"wish"`
	Story   bool `json:"story"`
	Whisper bool `json:"whisper"`
	Box     bool `json:"box"`
	Guide   bool `json:"guide"`
}

// ShareExcerpts 仅允许普通心愿和还愿故事展示公开摘录。
type ShareExcerpts struct {
	Wish  bool `json:"wish"`
	Story bool `json:"story"`
}

// ShareConfig 是完整的分享设置，不含分享对象数据和运营身份。
type ShareConfig struct {
	Slogan      string         `json:"slogan"`
	Intro       string         `json:"intro"`
	HomeLabel   string         `json:"home_label"`
	Hero        ShareHero      `json:"hero"`
	NativeTitle string         `json:"native_title"`
	NativeCover string         `json:"native_cover"`
	Sections    []ShareSection `json:"sections"`
	Posters     SharePosters   `json:"posters"`
	Excerpts    ShareExcerpts  `json:"excerpts"`
}

func defaultShareConfig() ShareConfig {
	return ShareConfig{
		Slogan: "在校园里，遇见同路人", Intro: "找个搭子、说说心事，读一篇同学写的校园攻略。",
		HomeLabel: "进入鲤愿池", Hero: ShareHero{Builtin: "pond"},
		NativeTitle: "鲤愿池 · 在校园里，遇见同路人", NativeCover: "hero",
		Sections: []ShareSection{
			{Key: "wish", Enabled: true, Description: "找搭子、发心愿，回应同学的期待"},
			{Key: "whisper", Enabled: true, Description: "说说心事，给彼此一个抱抱"},
			{Key: "guide", Enabled: true, Description: "看同学整理的生活与学习经验"},
			{Key: "story", Enabled: true, Description: "读一读心愿实现后的故事"},
		},
		Posters: SharePosters{Brand: true, Wish: true, Story: true, Whisper: true, Box: true, Guide: true},
	}
}

// exactShareJSON 逐层要求键名大小写和类型一致。强制布尔开关全部显式提交，拒绝缺失、重复或 null。
func exactShareJSON(raw []byte, out any) error {
	value := jsontext.Value(raw).Clone()
	if value.Canonicalize() != nil || json.Unmarshal(raw, out) != nil {
		return command.ErrInvalid
	}
	encoded, err := json.Marshal(out)
	typed := jsontext.Value(encoded)
	if err != nil || typed.Canonicalize() != nil || !bytes.Equal(value, typed) {
		return command.ErrInvalid
	}
	return nil
}

// ShareFieldError 只向调用方标识出错的配置字段，不返回文案或词库命中详情。
type ShareFieldError struct {
	Field string
	Err   error
}

// Error 返回稳定的错误类型。
func (e *ShareFieldError) Error() string { return e.Err.Error() }

// Unwrap 保留命令层错误映射。
func (e *ShareFieldError) Unwrap() error { return e.Err }

var shareLink = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*://|www\.|(?:[a-z0-9-]+\.)+[a-z]{2,}\b|(?:\d{1,3}\.){3}\d{1,3}|javascript:|data:)`)

type shareText struct {
	name  string
	value *string
	limit int
}

func (c *ShareConfig) texts() []shareText {
	fields := []shareText{
		{"slogan", &c.Slogan, 16},
		{"intro", &c.Intro, 48},
		{"home_label", &c.HomeLabel, 10},
		{"native_title", &c.NativeTitle, 32},
	}
	for i := range c.Sections {
		fields = append(fields, shareText{fmt.Sprintf("sections.%d.description", i), &c.Sections[i].Description, 24})
	}
	return fields
}

func (f shareText) normalize() error {
	value := strings.TrimSpace(*f.value)
	if !validText(value) || utf8.RuneCountInString(value) > f.limit || shareLink.MatchString(value) ||
		strings.ContainsAny(value, "<>{}") || strings.IndexFunc(*f.value, func(r rune) bool {
		return unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp, unicode.Bidi_Control)
	}) >= 0 {
		return &ShareFieldError{Field: f.name, Err: command.ErrInvalid}
	}
	*f.value = value
	return nil
}

func (c *ShareConfig) normalize() error {
	if c.Hero.ImageAssetID == "" {
		if c.Hero.Builtin != "pond" && c.Hero.Builtin != "pavilion" {
			return &ShareFieldError{Field: "hero", Err: command.ErrInvalid}
		}
	} else if c.Hero.Builtin != "" || !imageID(c.Hero.ImageAssetID) {
		return &ShareFieldError{Field: "hero", Err: command.ErrInvalid}
	}
	if c.NativeCover != "hero" && c.NativeCover != "builtin" {
		return &ShareFieldError{Field: "native_cover", Err: command.ErrInvalid}
	}
	remaining := map[string]bool{"wish": true, "whisper": true, "guide": true, "story": true}
	visible := false
	for _, section := range c.Sections {
		if !remaining[section.Key] {
			return &ShareFieldError{Field: "sections", Err: command.ErrInvalid}
		}
		delete(remaining, section.Key)
		visible = visible || section.Enabled
	}
	if !visible || len(remaining) != 0 {
		return &ShareFieldError{Field: "sections", Err: command.ErrInvalid}
	}
	for _, field := range c.texts() {
		if err := field.normalize(); err != nil {
			return err
		}
	}
	return nil
}

func storedShareConfig(raw []byte) (ShareConfig, error) {
	var c ShareConfig
	if exactShareJSON(raw, &c) != nil || c.normalize() != nil {
		return ShareConfig{}, command.ErrUnavailable
	}
	return c, nil
}

// PublicShareConfig 是小程序使用的线上配置，关闭栏目不带说明。
type PublicShareConfig struct {
	Schema   int   `json:"schema"`
	Revision int64 `json:"revision"`
	ShareConfig
}

// PublishedShareConfig 在单条查询中取得版本与对应快照，首次发布前始终使用内置值。
func (s *Service) PublishedShareConfig(ctx context.Context) (out PublicShareConfig, err error) {
	var current struct {
		Revision int64
		Config   json.RawMessage
	}
	err = s.db.WithContext(ctx).Table("public.share_config_state AS s").
		Select("coalesce(s.live_revision,0) AS revision, r.config").
		Joins("LEFT JOIN public.share_config_releases r ON r.revision=s.live_revision").
		Where("s.id=?", shareConfigID).Take(&current).Error
	if err != nil {
		return out, err
	}
	out = PublicShareConfig{Schema: shareSchema, Revision: current.Revision, ShareConfig: defaultShareConfig()}
	if current.Revision > 0 {
		out.ShareConfig, err = storedShareConfig(current.Config)
		if err != nil {
			return PublicShareConfig{}, err
		}
	}
	for i := range out.Sections {
		if !out.Sections[i].Enabled {
			out.Sections[i].Description = ""
		}
	}
	return out, nil
}

// ShareCapabilities 表示当前操作者可执行的动作，素材授权与草稿编辑分开。
type ShareCapabilities struct {
	Edit     bool `json:"edit"`
	Publish  bool `json:"publish"`
	Rollback bool `json:"rollback"`
	Assets   bool `json:"assets"`
}

// AdminShareConfig 为只读账号省略全部草稿信息。
type AdminShareConfig struct {
	Schema              int               `json:"schema"`
	Published           ShareConfig       `json:"published"`
	Revision            int64             `json:"revision"`
	PublishedAssetValid bool              `json:"published_asset_valid"`
	Capabilities        ShareCapabilities `json:"capabilities"`
	Draft               *ShareConfig      `json:"draft,omitempty"`
	DraftVersion        int64             `json:"draft_version,omitempty"`
	BaseRevision        *int64            `json:"base_revision,omitempty"`
	Stale               *bool             `json:"stale,omitempty"`
	DraftAssetValid     *bool             `json:"draft_asset_valid,omitempty"`
}

func shareViewer(ctx context.Context, db *gorm.DB, token string) (command.Actor, bool, error) {
	actor, err := adminauth.AuthorizeCommunity(ctx, db, token, adminauth.ManageShareConfiguration)
	if errors.Is(err, command.ErrForbidden) {
		actor, err = adminauth.AuthorizeCommunity(ctx, db, token, adminauth.ReadShareHistory)
		return actor, false, err
	}
	return actor, err == nil, err
}

// ShareSettings 复核当前运营授权。草稿、线上版和基线使用同一个状态行快照。
func (s *Service) ShareSettings(ctx context.Context, token string) (out AdminShareConfig, err error) {
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		actor, edit, err := shareViewer(ctx, db, token)
		if err != nil {
			return err
		}
		super := slices.Contains(actor.Roles, "super_admin")
		_, mediaErr := adminauth.AuthorizeCommunity(ctx, db, token, adminauth.ManageHomeBanners)
		if mediaErr != nil && !errors.Is(mediaErr, command.ErrForbidden) {
			return mediaErr
		}
		state, err := loadShareState(db, false)
		if err != nil {
			return err
		}
		out = AdminShareConfig{
			Schema: shareSchema, Revision: state.revision, Published: state.published,
			Capabilities: ShareCapabilities{Edit: edit, Publish: super, Rollback: super, Assets: mediaErr == nil},
		}
		if edit {
			stale := state.base != state.revision
			out.Draft, out.DraftVersion, out.BaseRevision, out.Stale = &state.draft, state.version, &state.base, &stale
		}
		return nil
	})
	if err != nil {
		return AdminShareConfig{}, err
	}
	// 在授权事务外验证不可变图片，避免对象存储等待占用管理员行锁。
	out.PublishedAssetValid = s.shareAssetValid(ctx, out.Published.Hero)
	if out.Draft != nil {
		valid := out.PublishedAssetValid
		if out.Draft.Hero != out.Published.Hero {
			valid = s.shareAssetValid(ctx, out.Draft.Hero)
		}
		out.DraftAssetValid = &valid
	}
	return out, nil
}
