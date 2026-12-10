package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

const imageConversionManifestLimit = 1 << 20

type imageConversionManifest struct {
	Version  int                    `json:"version"`
	Target   string                 `json:"target"`
	Prepared bool                   `json:"prepared"`
	Images   []imageConversionEntry `json:"images"`
}

type imageConversionEntry struct {
	Kind             string `json:"kind"`
	ID               string `json:"image_id"`
	Revision         int64  `json:"revision,omitempty"`
	LegacyVersion    string `json:"legacy_version"`
	ByteSize         int64  `json:"byte_size"`
	Width            int    `json:"width,omitempty"`
	Height           int    `json:"height,omitempty"`
	OwnerPresent     bool   `json:"owner_present,omitempty"`
	ObjectVersion    string `json:"object_version,omitempty"`
	ThumbnailVersion string `json:"thumbnail_version,omitempty"`
	PreviewVersion   string `json:"preview_version,omitempty"`
}

func (i imageConversionEntry) legacyKey() string {
	if i.contentImage() {
		return i.Kind + "-images/" + i.ID
	}
	return ""
}

func (i imageConversionEntry) newKey() string {
	switch i.Kind {
	case "random_avatar":
		return "random-profile-images/" + i.ID
	case "submission_qr":
		return "submission-qr/" + strconv.FormatInt(i.Revision, 10) + "/" + digestHex(i.LegacyVersion)
	default:
		return imageinput.ContentObjectKey(i.Kind, i.ID)
	}
}

func (i imageConversionEntry) contentImage() bool {
	return i.Kind == "wish" || i.Kind == "whisper"
}

func (i imageConversionEntry) newKeys() []string {
	key := i.newKey()
	if i.contentImage() {
		return []string{key, imageinput.ContentVariantKey(key, "thumbnail"), imageinput.ContentVariantKey(key, "preview")}
	}
	return []string{key}
}

func digestHex(value string) string {
	return strings.TrimPrefix(value, "sha256:")
}

func validConversionDigest(value string) bool {
	value = digestHex(value)
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == sha256.Size && hex.EncodeToString(raw) == value
}

func imageConversionDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (m imageConversionManifest) validate(target string) error {
	if m.Version != 1 || m.Target != target || m.Images == nil {
		return errors.New("迁移清单格式无效或与目标环境不一致")
	}
	seen := make(map[string]bool, len(m.Images))
	keys := make(map[string]bool, len(m.Images))
	for _, image := range m.Images {
		id, err := uuid.Parse(image.ID)
		identity := image.Kind + "/" + image.ID
		if err != nil || id.String() != image.ID || seen[identity] || !validConversionDigest(image.LegacyVersion) || !validConversionImage(image) {
			return errors.New("迁移清单包含无效或重复的图片记录")
		}
		seen[identity] = true
		for _, key := range image.newKeys() {
			if keys[key] {
				return errors.New("迁移清单包含重复的目标对象")
			}
			keys[key] = true
		}
		if m.Prepared {
			if !validConversionDigest(image.ObjectVersion) ||
				image.contentImage() && (!validConversionDigest(image.ThumbnailVersion) || !validConversionDigest(image.PreviewVersion)) ||
				!image.contentImage() && (image.ThumbnailVersion != "" || image.PreviewVersion != "") {
				return errors.New("迁移清单缺少对象校验摘要")
			}
		} else if image.ObjectVersion != "" || image.ThumbnailVersion != "" || image.PreviewVersion != "" {
			return errors.New("迁移清单准备状态无效")
		}
	}
	return nil
}

func validConversionImage(image imageConversionEntry) bool {
	switch image.Kind {
	case "wish", "whisper":
		return image.Revision == 0 && image.ByteSize > 0 && image.ByteSize <= 4<<20 && image.Width > 20 && image.Height > 20
	case "random_avatar":
		return image.Revision == 0 && image.ByteSize >= 8 && image.ByteSize <= 2<<20 && image.Width == 0 && image.Height == 0
	case "submission_qr":
		return image.Revision > 0 && image.ByteSize >= 8 && image.ByteSize <= 2<<20 && image.Width == 0 && image.Height == 0
	default:
		return false
	}
}

func readImageConversionManifest(path string) (imageConversionManifest, error) {
	var manifest imageConversionManifest
	info, err := os.Lstat(path)
	if err != nil {
		return manifest, err
	}
	if !info.Mode().IsRegular() || info.Size() > imageConversionManifestLimit || info.Mode().Perm()&0o077 != 0 {
		return manifest, errors.New("迁移清单必须使用私有权限的普通文件")
	}
	file, err := os.Open(path)
	if err != nil {
		return manifest, err
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, imageConversionManifestLimit+1))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&manifest); err != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) {
		return manifest, errors.New("迁移清单无法解析")
	}
	return manifest, nil
}

// writeImageConversionManifest 原子发布私有清单。首次写入采用独占链接，避免覆盖已有迁移证据。
func writeImageConversionManifest(path string, manifest imageConversionManifest, replace bool) error {
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil || len(data)+1 > imageConversionManifestLimit {
		return errors.New("迁移清单超出容量")
	}
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer directory.Close()
	file, err := os.CreateTemp(filepath.Dir(path), ".image-conversion-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(append(data, '\n'))
	syncErr := file.Sync()
	closeErr := file.Close()
	if err = errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	if replace {
		err = os.Rename(file.Name(), path)
	} else {
		err = os.Link(file.Name(), path)
	}
	if err != nil {
		return err
	}
	return directory.Sync()
}
