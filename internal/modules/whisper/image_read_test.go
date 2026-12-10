package whisper

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/google/uuid"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

type imageReadFixture struct {
	key     string
	version string
	data    []byte
	calls   int
}

func (*imageReadFixture) PutOnce(context.Context, string, []byte) (string, error) {
	return "", command.ErrUnavailable
}

func (f *imageReadFixture) Open(_ context.Context, key, version string) (io.ReadCloser, error) {
	f.calls++
	if key != f.key || version != f.version {
		return nil, command.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(f.data)), nil
}

// TestReadImageUsesStoredVariant 核对已保存规格的摘要、原图大小和旧对象隔离。
func TestReadImageUsesStoredVariant(t *testing.T) {
	ctx := context.Background()
	id := uuid.NewString()
	key := imageinput.ContentObjectKey("whisper", id)
	row := entity.WhisperImage{
		ID: id, ObjectKey: key, ObjectVersion: "original-version",
		PreviewVersion: "preview-version", ByteSize: 20,
	}
	fixture := &imageReadFixture{key: imageinput.ContentVariantKey(key, "preview"), version: row.PreviewVersion, data: []byte("fixture")}
	s := &Service{imageObjects: fixture, imageSlots: make(chan struct{}, 1)}
	data, err := s.readImageBytes(ctx, row, "preview")
	if err != nil || !bytes.Equal(data, fixture.data) {
		t.Fatal("预览应读取其独立对象", err)
	}
	if _, err = s.readImageBytes(ctx, row, "thumbnail"); !errors.Is(err, command.ErrUnavailable) || fixture.calls != 1 {
		t.Fatal("没有缩略图版本时不应读取其他对象", err, fixture.calls)
	}
	fixture.key, fixture.version = row.ObjectKey, row.ObjectVersion
	if _, err = s.readImageBytes(ctx, row, ""); !errors.Is(err, command.ErrUnavailable) || fixture.calls != 2 {
		t.Fatal("原图大小不符必须失败", err, fixture.calls)
	}
	row.ObjectKey = "whisper-images/" + id
	if _, err = s.readImageBytes(ctx, row, ""); !errors.Is(err, command.ErrUnavailable) || fixture.calls != 2 {
		t.Fatal("旧对象键不应回源", err, fixture.calls)
	}
}
