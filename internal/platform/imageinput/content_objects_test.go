package imageinput

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"reflect"
	"testing"
)

type storedTestImages map[string][]byte

func (images storedTestImages) PutOnce(_ context.Context, key string, data []byte) (string, error) {
	images[key] = bytes.Clone(data)
	return key, nil
}

func TestStoreContentImage(t *testing.T) {
	const id = "7c478c32-3a49-4d8e-80ff-c5eb42722646"
	var input bytes.Buffer
	if err := png.Encode(&input, image.NewRGBA(image.Rect(0, 0, 1800, 900))); err != nil {
		t.Fatal(err)
	}
	store := storedTestImages{}
	key := ContentObjectKey("wish", id)
	versions, err := StoreContentImage(context.Background(), store, key, input.Bytes())
	if err != nil || len(store) != 3 || !bytes.Equal(input.Bytes(), store[key]) {
		t.Fatalf("原始图片或展示规格未按预期保存：%+v，%v", versions, err)
	}
	for _, check := range []struct {
		version string
		width   int
	}{{versions.Thumbnail, 720}, {versions.Preview, 1600}} {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(store[check.version]))
		if err != nil || cfg.Width != check.width || cfg.Height != check.width/2 {
			t.Fatalf("展示图的尺寸或比例不符：%+v，%v", cfg, err)
		}
	}
	if !reflect.DeepEqual(ContentObjectKeysForRemoval("wish", key), []string{key, versions.Thumbnail, versions.Preview, "wish-images/" + id}) ||
		ContentObjectKeysForRemoval("whisper", key) != nil || ContentObjectKeysForRemoval("wish", versions.Preview) != nil {
		t.Fatal("图片回收未限定原图分组及业务命名空间")
	}
}
