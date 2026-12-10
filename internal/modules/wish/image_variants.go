package wish

import (
	"context"
	"io"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

func validImageVariant(variant string) bool {
	return variant == "" || variant == "thumbnail" || variant == "preview"
}

func (s *Service) readImageVariant(ctx context.Context, row entity.WishImage, variant string) ([]byte, error) {
	if s.imageObjects == nil || row.ObjectKey != imageinput.ContentObjectKey("wish", row.ID) {
		return nil, command.ErrUnavailable
	}
	version := row.ObjectVersion
	switch variant {
	case "thumbnail":
		version = row.ThumbnailVersion
	case "preview":
		version = row.PreviewVersion
	case "":
	default:
		return nil, command.ErrInvalid
	}
	if version == "" {
		return nil, command.ErrUnavailable
	}
	key := imageinput.ContentVariantKey(row.ObjectKey, variant)
	// 只合并同一对象摘要的读取，内容权限由调用方在读取前后独立复核。
	return s.imageReads.load(ctx, key+"\x00"+version, func() ([]byte, error) {
		select {
		case s.imageObjectSlots <- struct{}{}:
			defer func() { <-s.imageObjectSlots }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		reader, err := s.imageObjects.Open(ctx, key, version)
		if err != nil {
			return nil, command.ErrUnavailable
		}
		defer reader.Close()
		data, err := io.ReadAll(io.LimitReader(reader, ImageMaxBytes+1))
		if err != nil || len(data) == 0 || len(data) > ImageMaxBytes ||
			variant == "" && int64(len(data)) != row.ByteSize {
			clear(data)
			return nil, command.ErrUnavailable
		}
		return data, nil
	})
}
