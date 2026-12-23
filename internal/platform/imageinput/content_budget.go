package imageinput

import (
	"context"
	"io"
	"time"

	"go.uber.org/zap"
)

// ContentImageBudget 限制同进程内同时解码或生成配图的数量。COS 与审核请求不占用图像处理名额。
type ContentImageBudget struct {
	slot chan struct{}
}

// NewContentImageBudget 建立一个供心愿和悄悄话共用的处理名额。
func NewContentImageBudget() *ContentImageBudget {
	return NewSharedBudget(1)
}

// NewSharedBudget 仅允许显式选择双名额，未装配的服务继续使用单名额。
func NewSharedBudget(slots int) *ContentImageBudget {
	if slots != 2 {
		slots = 1
	}
	return &ContentImageBudget{slot: make(chan struct{}, slots)}
}

// ContentImageTimings 记录一次上传的处理段耗时，无关阶段为零。
type ContentImageTimings struct {
	Queue, Normalize, Safety, WeChat, Variants, Store time.Duration
}

// Fields 关联上传完成日志，无需记录图片、文件名或账号信息。
func (t ContentImageTimings) Fields() []zap.Field {
	return []zap.Field{
		zap.Duration("image_queue", t.Queue),
		zap.Duration("image_normalize", t.Normalize),
		zap.Duration("image_safety_scan", t.Safety),
		zap.Duration("image_wechat_review", t.WeChat),
		zap.Duration("image_variants", t.Variants),
		zap.Duration("image_store", t.Store),
	}
}

func (b *ContentImageBudget) run(ctx context.Context, timings *ContentImageTimings, elapsed *time.Duration, work func() error) error {
	start := time.Now()
	select {
	case <-ctx.Done():
		timings.Queue += time.Since(start)
		return ctx.Err()
	case b.slot <- struct{}{}:
		defer func() { <-b.slot }()
	}
	timings.Queue += time.Since(start)
	if err := ctx.Err(); err != nil {
		return err
	}
	start = time.Now()
	defer func() { *elapsed += time.Since(start) }()
	return work()
}

// Normalize 在共享预算内校验并编码原图。
func (b *ContentImageBudget) Normalize(ctx context.Context, source io.Reader, media string, maxBytes int64, timings *ContentImageTimings) (upload ContentUpload, err error) {
	err = b.run(ctx, timings, &timings.Normalize, func() error {
		upload, err = NormalizeContentUpload(source, media, maxBytes)
		return err
	})
	return upload, err
}

// LegacyPNG 在共享预算内按旧格式重建同键重试所需的规范化字节。
func (b *ContentImageBudget) LegacyPNG(ctx context.Context, upload *ContentUpload, maxBytes int64, timings *ContentImageTimings) (matched bool, err error) {
	err = b.run(ctx, timings, &timings.Normalize, func() error {
		matched = upload.UseLegacyPNG(maxBytes)
		return nil
	})
	return matched, err
}

// StoreContentImage 只在生成展示图时持有预算，再写入并校验 COS 对象。
func (b *ContentImageBudget) StoreContentImage(ctx context.Context, store contentObjectWriter, key string, data []byte, timings *ContentImageTimings) (StoredContentImage, error) {
	if err := validateContentImageKey(key, data); err != nil {
		return StoredContentImage{}, err
	}
	var variants contentVariants
	err := b.run(ctx, timings, &timings.Variants, func() error {
		var e error
		variants, e = makeContentVariants(data)
		return e
	})
	defer variants.clear()
	if err != nil {
		return StoredContentImage{}, err
	}
	start := time.Now()
	defer func() { timings.Store += time.Since(start) }()
	return writeContentImage(ctx, store, key, data, variants)
}
