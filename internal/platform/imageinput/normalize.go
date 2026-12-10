// Package imageinput 规范化上传的 JPEG 与 PNG 图片。
package imageinput

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
)

// MinUploadBytes 是用户上传图片的最小原始文件字节数。
const MinUploadBytes = 2*1024 + 1

// ContentMaxPixels 和 ContentMinEdge 是心愿及悄悄话配图的像素限制。
const (
	ContentMaxPixels = 16 << 20
	ContentMinEdge   = 21
)

// ErrImageInputTooSmall 表示原始上传文件没有超过最小字节限制。
var ErrImageInputTooSmall = errors.New("原图未达到最小字节数")

// ErrContentImageDimensions 表示配图的宽或高过小。
var ErrContentImageDimensions = errors.New("配图宽或高过小")

// ErrContentImageFormat 表示配图不是可处理的 JPEG 或 PNG。
var ErrContentImageFormat = errors.New("配图格式无效")

// ErrImageInputTooLarge 表示上传原图字节数超出配置上限。
var ErrImageInputTooLarge = errors.New("原图超过字节上限")

// ErrImageNormalizedTooLarge 表示移除元数据并重新编码后超出配置上限。
var ErrImageNormalizedTooLarge = errors.New("规范化图片超过字节上限")

// ErrImagePixelsExceeded 表示图片像素总数超出配置上限。
var ErrImagePixelsExceeded = errors.New("图片超过像素上限")

// ErrInvalid 表示无法验证输入图片。
var ErrInvalid = errors.New("图片无效")

// Validation 只保存图片校验的技术元数据，不保存图片内容、文件名或解码错误原文。
type Validation struct {
	Result          string
	InputBytes      int64
	InputTruncated  bool
	NormalizedBytes int64
	Width           int
	Height          int
}

// Normalize 先以字节/像素上限检查头部，再完整解码和重新编码，去除元数据及尾随载荷。
// 上限由装配方显式提供，不将测试参数固化为产品规则。
func Normalize(source io.Reader, mime string, maxBytes, maxPixels int64) ([]byte, Validation, error) {
	return normalize(source, mime, 0, maxBytes, maxPixels, nil)
}

// NormalizeUpload 在解码前校验用户上传的原始文件大小。
func NormalizeUpload(source io.Reader, mime string, maxBytes, maxPixels int64) ([]byte, Validation, error) {
	return normalize(source, mime, MinUploadBytes, maxBytes, maxPixels, nil)
}

// ContentUpload 持有规范化后的配图，JPEG 解码像素可按需重建旧版上传回执。
type ContentUpload struct {
	Validation
	Data   []byte
	Media  string
	legacy image.Image
}

// Digest 返回规范化字节的幂等请求摘要。
func (u *ContentUpload) Digest() string {
	sum := sha256.Sum256(u.Data)
	return hex.EncodeToString(sum[:])
}

// UseLegacyPNG 仅在旧回执校验时恢复之前的 PNG 字节，继续使用当时送审及存储的内容。
func (u *ContentUpload) UseLegacyPNG(maxBytes int64) bool {
	if u.legacy == nil {
		return false
	}
	pixels := u.legacy
	u.ForgetLegacy()
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, pixels); err != nil || int64(encoded.Len()) > maxBytes {
		clear(encoded.Bytes())
		return false
	}
	clear(u.Data)
	u.Data, u.Media = encoded.Bytes(), "image/png"
	u.NormalizedBytes = int64(len(u.Data))
	return true
}

// ForgetLegacy 在拿到上传预约后释放为旧回执重试保留的像素。
func (u *ContentUpload) ForgetLegacy() {
	u.legacy = nil
}

// Clear 清除本次规范化暂存数据。
func (u *ContentUpload) Clear() {
	clear(u.Data)
	u.ForgetLegacy()
}

// NormalizeContentUpload 重新编码 JPEG 及 PNG，保留原始分辨率与输入格式。
func NormalizeContentUpload(source io.Reader, mime string, maxBytes int64) (ContentUpload, error) {
	upload := ContentUpload{Media: mime}
	var encode func(*bytes.Buffer, image.Image) error
	if mime == "image/jpeg" {
		encode = func(dst *bytes.Buffer, pixels image.Image) error {
			upload.legacy = pixels
			// 优先保留细节，字节超限时仅降低 JPEG 品质，保留原像素尺寸。
			for _, quality := range []int{90, 80, 65} {
				clear(dst.Bytes())
				dst.Reset()
				if err := jpeg.Encode(dst, pixels, &jpeg.Options{Quality: quality}); err != nil {
					return err
				}
				if int64(dst.Len()) <= maxBytes {
					break
				}
			}
			return nil
		}
	}
	data, result, err := normalize(source, mime, MinUploadBytes, maxBytes, ContentMaxPixels, encode)
	if err != nil {
		if result.Result == "input_bytes_below_minimum" {
			err = ErrImageInputTooSmall
		} else if errors.Is(err, ErrInvalid) {
			err = ErrContentImageFormat
		}
		return ContentUpload{}, err
	}
	if result.Width < ContentMinEdge || result.Height < ContentMinEdge {
		clear(data)
		return ContentUpload{}, ErrContentImageDimensions
	}
	upload.Data, upload.Validation = data, result
	return upload, nil
}

func normalize(source io.Reader, mime string, minBytes, maxBytes, maxPixels int64, encode func(*bytes.Buffer, image.Image) error) (out []byte, validation Validation, err error) {
	validation.Result = "invalid_source_or_media_type"
	if source == nil || (mime != "image/png" && mime != "image/jpeg") {
		return nil, validation, ErrInvalid
	}
	validation.Result = "read_failed"
	raw, e := io.ReadAll(io.LimitReader(source, maxBytes+1))
	defer clear(raw)
	validation.InputBytes = int64(len(raw))
	validation.InputTruncated = validation.InputBytes > maxBytes
	if e != nil {
		return nil, validation, ErrInvalid
	}
	if validation.InputTruncated {
		validation.Result = "input_bytes_exceeded"
		return nil, validation, ErrImageInputTooLarge
	}
	if validation.InputBytes < minBytes {
		validation.Result = "input_bytes_below_minimum"
		return nil, validation, ErrInvalid
	}
	validation.Result = "header_decode_failed"
	config, format, e := image.DecodeConfig(bytes.NewReader(raw))
	if e != nil {
		return nil, validation, ErrInvalid
	}
	validation.Width, validation.Height = config.Width, config.Height
	validation.Result = "invalid_dimensions"
	if config.Width <= 0 || config.Height <= 0 {
		return nil, validation, ErrInvalid
	}
	validation.Result = "pixels_exceeded"
	if int64(config.Width) > maxPixels/int64(config.Height) {
		return nil, validation, ErrImagePixelsExceeded
	}
	validation.Result = "media_type_mismatch"
	if "image/"+format != mime {
		return nil, validation, ErrInvalid
	}
	validation.Result = "image_decode_failed"
	decoded, actual, e := image.Decode(bytes.NewReader(raw))
	if e != nil || actual != format {
		return nil, validation, ErrInvalid
	}
	var buffer bytes.Buffer
	// 统一无损编码已解码像素，避免再次JPEG量化损伤学生卡文字；只移除非像素元数据。
	validation.Result = "png_encode_failed"
	if encode == nil {
		e = png.Encode(&buffer, decoded)
	} else {
		validation.Result = "jpeg_encode_failed"
		e = encode(&buffer, decoded)
	}
	validation.NormalizedBytes = int64(buffer.Len())
	if e != nil {
		clear(buffer.Bytes())
		return nil, validation, ErrInvalid
	}
	if validation.NormalizedBytes > maxBytes {
		validation.Result = "normalized_bytes_exceeded"
		clear(buffer.Bytes())
		return nil, validation, ErrImageNormalizedTooLarge
	}
	validation.Result = "accepted"
	return buffer.Bytes(), validation, nil
}
