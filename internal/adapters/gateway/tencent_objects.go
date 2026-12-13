package gateway

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// PutOnce 使用从未启用版本控制的专用桶及禁止覆盖写入；应用版本是实际对象字节的 SHA-256。
// COS开启或暂停版本控制后会忽略禁止覆盖头，因此每次写入前检查并失败关闭。
func (t *Tencent) PutOnce(ctx context.Context, key string, data []byte) (version string, err error) {
	defer t.complete("cos_put", time.Now(), &err)
	if imageinput.IsStoredImageObjectKey(key) {
		media := http.DetectContentType(data)
		if media != "image/png" && media != "image/jpeg" {
			return "", command.ErrInvalid
		}
		return t.putOnce(ctx, key, data, media, true)
	}
	return t.putOnce(ctx, key, data, "application/octet-stream", false)
}

// RemoveStudentCard 幂等删除已由学生卡域核验的不可变私有对象。
func (t *Tencent) RemoveStudentCard(ctx context.Context, key string) (err error) {
	defer t.complete("cos_student_card_remove", time.Now(), &err)
	id, err := uuid.Parse(key)
	if err != nil || id.String() != key {
		return command.ErrInvalid
	}
	if err = t.requireUnversioned(ctx); err != nil {
		return err
	}
	status, headers, body, err := t.request(ctx, http.MethodDelete, t.objectURL(key), nil, nil, 8192)
	defer clear(body)
	if err != nil || headers.Get("x-cos-version-id") != "" || status != http.StatusNoContent && status != http.StatusNotFound {
		return command.ErrUnavailable
	}
	return nil
}

func (t *Tencent) putOnce(ctx context.Context, key string, data []byte, mediaType string, private bool) (string, error) {
	if !validObjectKey(key) || len(data) == 0 || int64(len(data)) > t.maxObjectBytes {
		return "", command.ErrInvalid
	}
	if e := t.requireUnversioned(ctx); e != nil {
		return "", e
	}
	digest := sha256.Sum256(data)
	version := "sha256:" + hex.EncodeToString(digest[:])
	md5sum := md5.Sum(data)
	headers := http.Header{
		"Content-Type":           {mediaType},
		"Content-Md5":            {base64.StdEncoding.EncodeToString(md5sum[:])},
		"X-Cos-Forbid-Overwrite": {"true"},
	}
	if private {
		headers.Set("X-Cos-Acl", "private")
		headers.Set("Cache-Control", "private, no-store")
	}
	status, responseHeaders, body, e := t.request(ctx, http.MethodPut, t.objectURL(key), data, headers, 8192)
	clear(body)
	if e != nil || responseHeaders.Get("x-cos-version-id") != "" || status != http.StatusOK && status != http.StatusConflict {
		return "", command.ErrUnavailable
	}
	// 首次写入、并发冲突与丢失响应后的重试都读取并校验完整对象字节。
	reader, e := t.open(ctx, key, version)
	if e != nil {
		return "", e
	}
	defer reader.Close()
	return version, nil
}

// requireUnversioned 拒绝会忽略禁止覆盖、或将删除变成隐藏旧版本的桶状态。
func (t *Tencent) requireUnversioned(ctx context.Context) error {
	status, _, raw, err := t.request(ctx, http.MethodGet, t.objects+"/?versioning", nil, nil, 4096)
	defer clear(raw)
	var state struct {
		XMLName xml.Name `xml:"VersioningConfiguration"`
		Status  []string
	}
	if err != nil || status != http.StatusOK || decodeTencentXML(raw, &state) != nil || len(state.Status) != 0 {
		return command.ErrUnavailable
	}
	return nil
}

// Open 只交付与应用版本摘要完全一致的对象数据。
func (t *Tencent) Open(ctx context.Context, key, version string) (reader io.ReadCloser, err error) {
	defer t.complete("cos_open", time.Now(), &err)
	return t.open(ctx, key, version)
}

func (t *Tencent) open(ctx context.Context, key, version string) (io.ReadCloser, error) {
	raw, result := t.inspectObject(ctx, key, version)
	if result == "invalid_metadata" {
		return nil, command.ErrInvalid
	}
	if (result == "missing" || result == "digest_mismatch" || result == "oversized") && strings.HasPrefix(key, "banner-asset-images/") {
		return nil, errors.Join(command.ErrUnavailable, imageinput.ErrStoredImageInvalid)
	}
	if result != "verified" {
		return nil, command.ErrUnavailable
	}
	return &privateObject{Reader: bytes.NewReader(raw), data: raw}, nil
}

// VerifyStoredObject 只读 COS 并复核已有存储摘要，供运维盘点区分对象缺失和读取异常。
func (t *Tencent) VerifyStoredObject(ctx context.Context, key, version string) string {
	raw, result := t.inspectObject(ctx, key, version)
	clear(raw)
	return result
}

func (t *Tencent) inspectObject(ctx context.Context, key, version string) ([]byte, string) {
	if !validObjectKey(key) || !strings.HasPrefix(version, "sha256:") || len(version) != 71 {
		return nil, "invalid_metadata"
	}
	if _, err := hex.DecodeString(version[7:]); err != nil {
		return nil, "invalid_metadata"
	}
	limit := t.maxObjectBytes
	isBanner := strings.HasPrefix(key, "banner-asset-images/")
	if isBanner {
		limit = min(limit, imageinput.BannerAssetMaxBytes)
	}
	status, _, raw, err := t.request(ctx, http.MethodGet, t.objectURL(key), nil, nil, limit)
	if err == nil && status == http.StatusNotFound {
		clear(raw)
		return nil, "missing"
	}
	if isBanner && status == http.StatusOK && errors.Is(err, errTencentResponseTooLarge) {
		return nil, "oversized"
	}
	if err != nil || status != http.StatusOK || len(raw) == 0 {
		clear(raw)
		return nil, "unavailable"
	}
	digest := sha256.Sum256(raw)
	if "sha256:"+hex.EncodeToString(digest[:]) != version {
		clear(raw)
		return nil, "digest_mismatch"
	}
	return raw, "verified"
}

func validObjectKey(key string) bool {
	return key != "" && len(key) <= 1024 && key != "." && key != ".." && !strings.ContainsAny(key, "\r\n\x00")
}

// privateObject 持有已校验的对象响应，关闭时清除缓冲并阻止继续读取。
type privateObject struct {
	*bytes.Reader
	data []byte
}

// Close 清除当前对象的响应缓冲，调用后不能继续读取该版本。
func (o *privateObject) Close() error {
	clear(o.data)
	o.Reader.Reset(nil)
	return nil
}
