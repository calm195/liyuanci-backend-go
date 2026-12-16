package app

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/calm195/liyuanci-backend-go/internal/modules/care"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
)

func TestCareAudienceProjection(t *testing.T) {
	published := care.Version{
		Version: 8,
		Resources: care.Resources{
			VerifiedOn: "2026-01-01",
			Notice:     "仅本人卡片文案",
			Channels: []care.Channel{
				{Kind: "hotline", Use: "public", Label: "其他渠道", Contact: "仅供目录", SourceURL: "https://example.invalid/extra"},
				{Kind: "hotline", Use: "hotline_24_hours", Label: "演示渠道", Contact: "演示全天专线", SourceURL: "https://example.invalid/line"},
				{Kind: "school_appointment", Use: "appointment", Label: "校内预约", Contact: "演示预约入口", SourceURL: "https://example.invalid/school"},
			},
		},
	}
	if !published.Valid() {
		t.Fatal("有效样例被拒绝")
	}
	directory := careDirectory(published)
	raw, err := json.Marshal(directory)
	if err != nil || strings.Contains(string(raw), published.Notice) || strings.Contains(string(raw), "\"use\"") || len(directory.Items) != 3 ||
		*directory.Version != 8 || *directory.VerifiedAt != "2026-01-01T00:00:00Z" {
		t.Fatal("公共目录与卡片未隔离或目录字段有误")
	}
	card := moderation.ProjectPublishedCare(published)
	if card == nil || card.Version != "8" || card.VerifiedAt != published.VerifiedOn || card.Notice != published.Notice ||
		card.Hotline24Hours != "演示全天专线" || card.Appointment != "演示预约入口" || strings.Contains(card.Source, "extra") {
		t.Fatal("本人卡片引用了未指定的渠道")
	}
	for _, tc := range []struct {
		name   string
		change func(*care.Version)
	}{
		{"多条全天渠道", func(v *care.Version) { v.Channels[0].Use = "hotline_24_hours" }},
		{"缺少预约方式", func(v *care.Version) { v.Channels[2].Contact = " " }},
		{"无效来源", func(v *care.Version) { v.Channels[1].SourceURL = "http://example.invalid" }},
		{"未指定全天渠道", func(v *care.Version) { v.Channels[1].Use = "public" }},
		{"缺少核验日期", func(v *care.Version) { v.VerifiedOn = "" }},
		{"文案为空", func(v *care.Version) { v.Notice = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := published
			bad.Channels = append([]care.Channel(nil), published.Channels...)
			tc.change(&bad)
			if bad.Valid() {
				t.Fatal("无效配置可发布")
			}
		})
	}
}
