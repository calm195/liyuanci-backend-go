package wish

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"testing"

	"github.com/google/uuid"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// TestImageVariantsReadPrivateObjects 核对独立规格及其缓存版本。
func TestImageVariantsReadPrivateObjects(t *testing.T) {
	ctx := context.Background()
	objects := &wishImageMemory{data: make(map[string][]byte)}
	service := &Service{
		imageObjects:     objects,
		imageReads:       newImageCache(),
		imageObjectSlots: make(chan struct{}, 2),
	}
	id := uuid.NewString()
	var original bytes.Buffer
	if err := png.Encode(&original, image.NewRGBA(image.Rect(0, 0, 1800, 900))); err != nil {
		t.Fatal(err)
	}
	row := entity.WishImage{ID: id, ObjectKey: imageinput.ContentObjectKey("wish", id), ByteSize: int64(original.Len())}
	stored, err := imageinput.StoreContentImage(ctx, objects, row.ObjectKey, original.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	row.ObjectVersion, row.ThumbnailVersion, row.PreviewVersion = stored.Original, stored.Thumbnail, stored.Preview
	for _, tc := range []struct {
		variant string
		width   int
	}{
		{"thumbnail", 720}, {"preview", 1600}, {"", 1800}, {"thumbnail", 720},
	} {
		data, err := service.readImageVariant(ctx, row, tc.variant)
		if err != nil {
			t.Fatal(err)
		}
		config, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || config.Width != tc.width || config.Height != tc.width/2 {
			t.Fatal(config, err)
		}
		if tc.variant == "" && !bytes.Equal(data, original.Bytes()) {
			t.Fatal("原图对象未保持规范化字节")
		}
		clear(data)
	}
	if objects.opens != 3 {
		t.Fatal("应分别读取三种对象，并复用重复的规格", objects.opens)
	}
	row.ThumbnailVersion = "changed"
	if _, err := service.readImageVariant(ctx, row, "thumbnail"); !errors.Is(err, command.ErrUnavailable) {
		t.Fatal("新版本错误复用旧图", err)
	}
	row.ObjectKey = "wish-images/" + id
	if _, err := service.readImageVariant(ctx, row, ""); !errors.Is(err, command.ErrUnavailable) || objects.opens != 4 {
		t.Fatal("旧对象键不应进入在线读取", err, objects.opens)
	}
}
