package imageinput

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"

	"golang.org/x/image/draw"
)

// Display 从已规范化的图片生成等比展示图，不放大小图，也不改变学生卡的原始处理策略。
// PNG 保留透明像素；普通照片使用 JPEG，避免原尺寸无损图片占用列表下载带宽。
func Display(source []byte, edge int, preservePNG bool) ([]byte, string, error) {
	if edge < 1 || edge > 1600 {
		return nil, "", ErrInvalid
	}
	pixels, format, err := decodeDisplay(source)
	if err != nil {
		return nil, "", err
	}
	return encodeDisplay(source, pixels, format, edge, preservePNG, func(dst *image.RGBA, src image.Image) {
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	})
}

func decodeDisplay(source []byte) (image.Image, string, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(source))
	if err != nil || config.Width <= 0 || config.Height <= 0 || int64(config.Width)*int64(config.Height) > 16<<20 {
		return nil, "", ErrInvalid
	}
	pixels, _, err := image.Decode(bytes.NewReader(source))
	if err != nil {
		return nil, "", ErrInvalid
	}
	return pixels, format, nil
}

func encodeDisplay(source []byte, pixels image.Image, format string, edge int, preservePNG bool, resize func(*image.RGBA, image.Image)) ([]byte, string, error) {
	width, height := pixels.Bounds().Dx(), pixels.Bounds().Dy()
	w, h := width, height
	if longest := max(w, h); longest > edge {
		w, h = max(1, w*edge/longest), max(1, h*edge/longest)
		resized := image.NewRGBA(image.Rect(0, 0, w, h))
		resize(resized, pixels)
		pixels = resized
	}
	opaque, ok := pixels.(interface{ Opaque() bool })
	var encoded bytes.Buffer
	var err error
	media := "image/jpeg"
	if preservePNG || !ok || !opaque.Opaque() {
		media = "image/png"
		err = png.Encode(&encoded, pixels)
	} else {
		err = jpeg.Encode(&encoded, pixels, &jpeg.Options{Quality: 80})
	}
	if err != nil {
		return nil, "", ErrInvalid
	}
	if w == width && h == height && encoded.Len() >= len(source) {
		return bytes.Clone(source), "image/" + format, nil
	}
	return encoded.Bytes(), media, nil
}
