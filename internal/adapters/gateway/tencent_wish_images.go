package gateway

import (
	"context"
	"net/http"
	"time"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// RemoveWishImage 仅删除心愿图片独立前缀内的对象，外部删除允许安全重试。
func (t *Tencent) RemoveWishImage(ctx context.Context, key string) (err error) {
	defer t.complete("cos_wish_image_remove", time.Now(), &err)
	return t.removeContentImage(ctx, key, "wish")
}

// RemoveWhisperImage 移除属于悄悄话的私有图片对象。
func (t *Tencent) RemoveWhisperImage(ctx context.Context, key string) (err error) {
	defer t.complete("cos_whisper_image_remove", time.Now(), &err)
	return t.removeContentImage(ctx, key, "whisper")
}

// RemovePreparedImageObject 删除盘点转换命令确认无业务引用的单个新格式对象。
func (t *Tencent) RemovePreparedImageObject(ctx context.Context, key string) (err error) {
	defer t.complete("cos_prepared_image_remove", time.Now(), &err)
	if !imageinput.IsStoredImageObjectKey(key) {
		return command.ErrInvalid
	}
	if err = t.requireUnversioned(ctx); err != nil {
		return err
	}
	return t.removeImageObject(ctx, key)
}

func (t *Tencent) removeContentImage(ctx context.Context, key, kind string) error {
	keys := imageinput.ContentObjectKeysForRemoval(kind, key)
	if len(keys) == 0 {
		return command.ErrInvalid
	}
	if err := t.requireUnversioned(ctx); err != nil {
		return err
	}
	for _, objectKey := range keys {
		if err := t.removeImageObject(ctx, objectKey); err != nil {
			return err
		}
	}
	return nil
}

func (t *Tencent) removeImageObject(ctx context.Context, key string) error {
	status, headers, body, err := t.request(ctx, http.MethodDelete, t.objectURL(key), nil, nil, 8192)
	defer clear(body)
	if err != nil || headers.Get("x-cos-version-id") != "" || status != http.StatusNoContent && status != http.StatusNotFound {
		return command.ErrUnavailable
	}
	return nil
}
