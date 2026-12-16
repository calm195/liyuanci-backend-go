package app

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
	"github.com/calm195/liyuanci-backend-go/internal/modules/care"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
)

func legacyCare(cfg RuntimeSettings) adminauth.LegacyCare {
	return func(ctx context.Context) (v adminauth.CareView, err error) {
		r, err := loadResources(ctx, cfg)
		if err != nil {
			return v, err
		}
		h := r.Catalog.Help
		v.Channels = []care.Channel{}
		if h.Version != nil {
			v.LegacyVersion = *h.Version
		}
		if h.VerifiedAt != nil {
			if t, e := time.Parse(time.RFC3339, *h.VerifiedAt); e == nil {
				v.VerifiedOn = t.UTC().Format(time.DateOnly)
			}
		}
		for _, item := range h.Items {
			v.Channels = append(v.Channels, care.Channel{Kind: item.Kind, Label: item.Label, Contact: item.Contact, SourceURL: item.SourceURL, Use: "public"})
		}
		if c := r.Care; c != nil {
			v.Legacy = &adminauth.LegacyCard{Version: c.Version, Source: c.Source, VerifiedAt: c.VerifiedAt, Hotline: c.Hotline24Hours, Appointment: c.Appointment, Notice: c.Notice}
			v.Notice = c.Notice
		}
		return v, nil
	}
}

func careDirectory(v care.Version) whisper.HelpDirectory {
	verified := v.VerifiedOn + "T00:00:00Z"
	out := whisper.HelpDirectory{Status: "ready", Version: &v.Version, VerifiedAt: &verified}
	for _, ch := range v.Channels {
		out.Items = append(out.Items, whisper.HelpItem{Kind: ch.Kind, Label: ch.Label, Contact: ch.Contact, SourceURL: ch.SourceURL})
	}
	return out
}

// runtimeCareResources 让启动及就绪探针使用生效配置，避免已归并后仍要求静态资料有效。
// 每次投递仍在完成事务内重读，启动时快照不能替代投递时的核验。
func runtimeCareResources(ctx context.Context, db *gorm.DB, cfg RuntimeSettings) (ResourcesFile, error) {
	r, err := loadResources(ctx, cfg)
	if err != nil {
		return ResourcesFile{}, err
	}
	published, err := care.Latest(ctx, db)
	if err != nil {
		return ResourcesFile{}, err
	}
	if published.Version > 0 {
		r.Catalog.Help = careDirectory(published)
		r.Care = moderation.ProjectPublishedCare(published)
	}
	return r, nil
}
