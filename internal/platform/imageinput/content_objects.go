package imageinput

import (
	"context"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// ErrStoredImageInvalid 标注对象不存在或字节已不匹配。
var ErrStoredImageInvalid = errors.New("已保存图片不存在或摘要不符")

// BannerAssetMaxBytes 是轮播原图在接收、存储验证和公开读取时统一使用的字节上限。
const BannerAssetMaxBytes = 4 << 20

// ContentObjectKey 返回内容图片原图的不可变对象键。
func ContentObjectKey(kind, id string) string {
	return kind + "-images/" + id + "/original"
}

// ContentVariantKey 从原图对象键派生同组展示图的对象键。
func ContentVariantKey(key, variant string) string {
	if variant == "" || variant == "original" {
		return key
	}
	return strings.TrimSuffix(key, "/original") + "/" + variant
}

// IsContentObjectKey 校验新格式的内容图片对象键及所属模块。
func IsContentObjectKey(kind, key string) bool {
	if kind != "wish" && kind != "whisper" {
		return false
	}
	name, ok := strings.CutPrefix(key, kind+"-images/")
	id, variant, split := strings.Cut(name, "/")
	parsed, err := uuid.Parse(id)
	return ok && split && err == nil && id == parsed.String() &&
		(variant == "original" || variant == "thumbnail" || variant == "preview")
}

// IsManagedImageObjectKey 校验运营配置图片的对象命名空间。
func IsManagedImageObjectKey(key string) bool {
	if id, ok := strings.CutPrefix(key, "random-profile-images/"); ok {
		parsed, err := uuid.Parse(id)
		return err == nil && id == parsed.String()
	}
	if id, ok := strings.CutPrefix(key, "banner-asset-images/"); ok {
		parsed, err := uuid.Parse(id)
		return err == nil && id == parsed.String()
	}
	name, ok := strings.CutPrefix(key, "submission-qr/")
	version, digest, split := strings.Cut(name, "/")
	number, err := strconv.ParseInt(version, 10, 64)
	if !ok || !split || err != nil || number <= 0 || strconv.FormatInt(number, 10) != version || len(digest) != 64 || strings.ToLower(digest) != digest {
		return false
	}
	_, err = hex.DecodeString(digest)
	return err == nil
}

// IsStoredImageObjectKey 限定可直接作为实际图片读写的新格式命名空间。
func IsStoredImageObjectKey(key string) bool {
	return IsContentObjectKey("wish", key) || IsContentObjectKey("whisper", key) || IsManagedImageObjectKey(key)
}

// ContentObjectKeysForRemoval 校验归属，并返回图片的全部对象键。
// 已转换图片删除时同时回收旧密文副本，保持既有删除意图。
func ContentObjectKeysForRemoval(kind, key string) []string {
	if strings.HasSuffix(key, "/original") && IsContentObjectKey(kind, key) {
		return []string{key, ContentVariantKey(key, "thumbnail"), ContentVariantKey(key, "preview"), strings.TrimSuffix(key, "/original")}
	}
	id, ok := strings.CutPrefix(key, kind+"-images/")
	if parsed, err := uuid.Parse(id); ok && err == nil && id == parsed.String() && (kind == "wish" || kind == "whisper") {
		return []string{key}
	}
	return nil
}

// StoredContentImage 保存原图和两个展示规格的存储摘要。
type StoredContentImage struct {
	Original  string
	Thumbnail string
	Preview   string
}

type contentObjectWriter interface {
	PutOnce(context.Context, string, []byte) (string, error)
}

// StoreContentImage 生成展示图，再按不可变写入协议保存三个规格。
// 调用方在全部成功后才提交数据库引用，失败后可按原输入重试。
func StoreContentImage(ctx context.Context, store contentObjectWriter, key string, data []byte) (StoredContentImage, error) {
	if err := validateContentImageKey(key, data); err != nil {
		return StoredContentImage{}, err
	}
	variants, err := makeContentVariants(data)
	defer variants.clear()
	if err != nil {
		return StoredContentImage{}, err
	}
	return writeContentImage(ctx, store, key, data, variants)
}

func validateContentImageKey(key string, data []byte) error {
	if (!IsContentObjectKey("wish", key) && !IsContentObjectKey("whisper", key)) || !strings.HasSuffix(key, "/original") || len(data) == 0 || len(data) > 4<<20 {
		return ErrInvalid
	}
	return nil
}

type contentVariants struct {
	thumbnail, preview []byte
}

func (v contentVariants) clear() {
	clear(v.thumbnail)
	clear(v.preview)
}

// PrivateContentVariants 为单独加密保存的私有内容提供与公开配图一致的展示规格。
func PrivateContentVariants(data []byte) (thumbnail, preview []byte, err error) {
	v, err := makeContentVariants(data)
	if err != nil {
		v.clear()
		return nil, nil, err
	}
	return v.thumbnail, v.preview, nil
}

func makeContentVariants(data []byte) (v contentVariants, err error) {
	pixels, format, err := decodeDisplay(data)
	if err != nil {
		return v, err
	}
	v.thumbnail, _, err = encodeDisplay(data, pixels, format, 720, false, resizeContent)
	if err != nil {
		return v, err
	}
	v.preview, _, err = encodeDisplay(data, pixels, format, 1600, false, resizeContent)
	if err == nil && len(v.preview) > 4<<20 {
		// 保留透明度的 PNG 可能超出管理端的传输预算，改用更小规格。
		clear(v.preview)
		v.preview, _, err = encodeDisplay(data, pixels, format, 800, false, resizeContent)
	}
	return v, err
}

func writeContentImage(ctx context.Context, store contentObjectWriter, key string, data []byte, v contentVariants) (stored StoredContentImage, err error) {
	stored.Original, err = store.PutOnce(ctx, key, data)
	if err != nil {
		return stored, err
	}
	stored.Thumbnail, err = store.PutOnce(ctx, ContentVariantKey(key, "thumbnail"), v.thumbnail)
	if err != nil {
		return stored, err
	}
	stored.Preview, err = store.PutOnce(ctx, ContentVariantKey(key, "preview"), v.preview)
	if err != nil {
		return stored, err
	}
	if stored.Original == "" || stored.Thumbnail == "" || stored.Preview == "" {
		return StoredContentImage{}, ErrInvalid
	}
	return stored, nil
}
