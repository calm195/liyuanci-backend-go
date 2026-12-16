// Package care 在同一份发布快照上区分公共渠道与仅属于个人卡的文案。
package care

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// Channel 用 Use 明确指定个人卡采用的两条渠道，其他条目只展示于公共目录。
type Channel struct {
	Kind      string `json:"kind"`
	Label     string `json:"label"`
	Contact   string `json:"contact"`
	SourceURL string `json:"source_url"`
	Use       string `json:"use"`
}

// Resources 从管理员发布到版本化存储的核验资料。
type Resources struct {
	VerifiedOn string    `json:"verified_on"`
	Channels   []Channel `json:"channels"`
	Notice     string    `json:"notice"`
}

// Version 仅供已授权的后台和内部投影使用。
type Version struct {
	Version int64 `json:"version"`
	Resources
}

// Valid 同时校验公共目录规范和卡片字段限制。
func (r Resources) Valid() bool {
	if _, err := time.Parse(time.DateOnly, r.VerifiedOn); err != nil || !validText(r.Notice, 500) || len(r.Channels) < 2 {
		return false
	}
	hotline, appointment := 0, 0
	for _, c := range r.Channels {
		u, err := url.Parse(c.SourceURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(c.SourceURL) > 2000 || strings.ContainsAny(c.SourceURL, " \t\r\n") || !validText(c.Label, 500) || !validText(c.Contact, 500) {
			return false
		}
		if c.Kind != "hotline" && c.Kind != "school_appointment" {
			return false
		}
		switch c.Use {
		case "public":
		case "hotline_24_hours":
			if c.Kind != "hotline" {
				return false
			}
			hotline++
		case "appointment":
			if c.Kind != "school_appointment" {
				return false
			}
			appointment++
		default:
			return false
		}
	}
	return hotline == 1 && appointment == 1
}

func validText(s string, n int) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= n && strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }) < 0
}

// Latest 只在尚无发布版本时返回零版本。读取出错绝不回落到旧配置。
func Latest(ctx context.Context, db *gorm.DB) (v Version, err error) {
	var row entity.CareResourceVersion
	result := db.WithContext(ctx).Select("version", "resource").Order("version DESC").Limit(1).Find(&row)
	if result.Error != nil {
		return v, result.Error
	}
	if result.RowsAffected == 0 {
		return v, nil
	}
	if json.Unmarshal(row.Resource, &v.Resources) != nil || !v.Valid() {
		return Version{}, command.ErrUnavailable
	}
	v.Version = row.Version
	return v, nil
}
