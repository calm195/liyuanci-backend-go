package imageinput

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"math/rand"
	"net/http"
	"testing"
)

func TestUploadInputMinimum(t *testing.T) {
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 32, 32))); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{2047, 2048, 2049} {
		input := make([]byte, size)
		copy(input, picture.Bytes())
		data, result, err := NormalizeUpload(bytes.NewReader(input), "image/png", 4096, 1024)
		if size <= 2048 {
			if !errors.Is(err, ErrInvalid) || result.Result != "input_bytes_below_minimum" || result.Width != 0 {
				t.Fatalf("%d 字节应该在解码前拒绝：%+v %v", size, result, err)
			}
		} else if err != nil || len(data) == 0 || len(data) > 2048 {
			t.Fatalf("下限按传入字节计算：%+v %v", result, err)
		}
	}
	if _, _, err := Normalize(bytes.NewReader(picture.Bytes()), "image/png", 4096, 1024); err != nil {
		t.Fatal("供应商生成的小尺寸图片仍可规范化", err)
	}
}

func TestContentJPEGUploadKeepsFormatAndFitsBudget(t *testing.T) {
	const limit = 4 << 20
	picture := image.NewRGBA(image.Rect(0, 0, 1800, 1200))
	random := rand.New(rand.NewSource(53))
	if _, err := random.Read(picture.Pix); err != nil {
		t.Fatal(err)
	}
	for i := 3; i < len(picture.Pix); i += 4 {
		picture.Pix[i] = 255
	}
	var input bytes.Buffer
	if err := jpeg.Encode(&input, picture, &jpeg.Options{Quality: 93}); err != nil {
		t.Fatal(err)
	}
	if input.Len() < 1<<20 || input.Len() > limit {
		t.Fatalf("测试 JPEG 不在原始文件大小范围内：%d", input.Len())
	}
	trailer := []byte("synthetic metadata outside the image")
	input.Write(trailer)
	_, legacy, err := NormalizeUpload(bytes.NewReader(input.Bytes()), "image/jpeg", limit, ContentMaxPixels)
	if !errors.Is(err, ErrImageNormalizedTooLarge) || legacy.NormalizedBytes <= limit {
		t.Fatalf("测试应复现转 PNG 超限：%+v %v", legacy, err)
	}
	upload, err := NormalizeContentUpload(bytes.NewReader(input.Bytes()), "image/jpeg", limit)
	if err != nil {
		t.Fatal(err)
	}
	defer upload.Clear()
	if upload.Media != "image/jpeg" || http.DetectContentType(upload.Data) != upload.Media ||
		len(upload.Data) > limit || bytes.Contains(upload.Data, trailer) {
		t.Fatal("配图未保存为去除尾随内容且在预算内的 JPEG")
	}
	config, err := jpeg.DecodeConfig(bytes.NewReader(upload.Data))
	if err != nil || config.Width != 1800 || config.Height != 1200 {
		t.Fatalf("原图像素尺寸变化：%+v %v", config, err)
	}
	t.Logf("输入 JPEG %d 字节，旧 PNG %d 字节，重新编码 JPEG %d 字节", upload.InputBytes, legacy.NormalizedBytes, upload.NormalizedBytes)
}

func TestContentJPEGLegacyReplayBytes(t *testing.T) {
	var input bytes.Buffer
	if err := jpeg.Encode(&input, image.NewRGBA(image.Rect(0, 0, 32, 32)), nil); err != nil {
		t.Fatal(err)
	}
	input.Write(make([]byte, MinUploadBytes))
	want, _, err := NormalizeUpload(bytes.NewReader(input.Bytes()), "image/jpeg", 4<<20, ContentMaxPixels)
	if err != nil {
		t.Fatal(err)
	}
	upload, err := NormalizeContentUpload(bytes.NewReader(input.Bytes()), "image/jpeg", 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer upload.Clear()
	if !upload.UseLegacyPNG(4<<20) || upload.Media != "image/png" || !bytes.Equal(upload.Data, want) {
		t.Fatal("旧版回执重试的 PNG 字节变化")
	}
}
