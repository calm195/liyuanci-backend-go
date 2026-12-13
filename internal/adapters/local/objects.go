// Package local 实现本机密钥、身份摘要和原文复核策略；Objects仅供开发存储。
// 应用宿主负责环境准入；本包不读取配置、不创建数据库、不装配业务服务。
package local

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// IdentityKeys 只接受固定本机引用，包裹密钥和身份检索密钥按用途分别派生。
type IdentityKeys struct {
	WrapKey, LookupKey []byte
	Logger             *zap.Logger
}

func completed(log *zap.Logger, operation string, start time.Time, err *error) {
	result := "success"
	if *err != nil {
		result = "failure"
	}
	log.Info(
		"本机资源操作完成",
		zap.String("operation", operation),
		zap.String("result", result),
		zap.Duration("duration", time.Since(start)),
	)
}

// Wrap 使用固定本机用途封装数据密钥，随机nonce不改变持久引用。
func (k *IdentityKeys) Wrap(ctx context.Context, key []byte) (ref string, out []byte, err error) {
	defer completed(k.Logger, "wrap", time.Now(), &err)
	if err = ctx.Err(); err != nil {
		return
	}
	block, err := aes.NewCipher(k.WrapKey)
	if err != nil {
		return
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return
	}
	return "local-wrap-v1", append(nonce, gcm.Seal(nil, nonce, key, []byte("local-wrap-v1"))...), nil
}

// Unwrap 只解包固定本机引用，错误引用或认证失败不会返回明文。
func (k *IdentityKeys) Unwrap(ctx context.Context, ref string, data []byte) (out []byte, err error) {
	defer completed(k.Logger, "unwrap", time.Now(), &err)
	if err = ctx.Err(); err != nil {
		return
	}
	if ref != "local-wrap-v1" || len(data) < 28 {
		return nil, command.ErrUnavailable
	}
	block, err := aes.NewCipher(k.WrapKey)
	if err != nil {
		return
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return
	}
	return gcm.Open(nil, data[:12], data[12:], []byte(ref))
}

// Digest 按身份用途隔离检索摘要，不调用外部KMS。
func (k *IdentityKeys) Digest(ctx context.Context, ref, purpose string, data []byte) (out []byte, err error) {
	defer completed(k.Logger, "digest", time.Now(), &err)
	if err = ctx.Err(); err != nil {
		return
	}
	if ref != "local-lookup-v1" || (purpose != "openid" && purpose != "student_number") {
		return nil, command.ErrUnavailable
	}
	return securedata.LookupDigest(k.LookupKey, purpose, string(data))
}

// Objects 用密文摘要命名不可变版本，随机业务键经哈希后不能形成路径穿越。
// 同目录临时文件写完并同步后才以硬链接发布，读者永远看不到半写文件。
type Objects struct {
	Root   string
	Logger *zap.Logger
}

func (o *Objects) path(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(o.Root, hex.EncodeToString(sum[:]))
}

// RemoveStudentCard 幂等清理隔离环境中的已废弃私有学生卡对象。
func (o *Objects) RemoveStudentCard(ctx context.Context, key string) (err error) {
	defer completed(o.Logger, "student_card_remove", time.Now(), &err)
	if err = ctx.Err(); err != nil {
		return err
	}
	id, err := uuid.Parse(key)
	if err != nil || id.String() != key {
		return command.ErrInvalid
	}
	return o.removePrivateObject(key)
}

// RemovePreparedImageObject 只允许回收离线转换命令生成的单个新格式对象。
func (o *Objects) RemovePreparedImageObject(ctx context.Context, key string) (err error) {
	defer completed(o.Logger, "prepared_image_remove", time.Now(), &err)
	if err = ctx.Err(); err != nil {
		return err
	}
	if !imageinput.IsStoredImageObjectKey(key) {
		return command.ErrInvalid
	}
	return o.removePrivateObject(key)
}

func (o *Objects) removePrivateObject(key string) error {
	if e := os.Remove(o.path(key)); e != nil && !os.IsNotExist(e) {
		return command.ErrUnavailable
	}
	dir, err := os.Open(o.Root)
	if err != nil {
		return command.ErrUnavailable
	}
	defer dir.Close()
	return dir.Sync()
}

// PutOnce 用临时文件、同步和原子硬链接发布对象数据；同键不同内容拒绝覆盖。
func (o *Objects) PutOnce(ctx context.Context, key string, data []byte) (version string, err error) {
	defer completed(o.Logger, "object_put", time.Now(), &err)
	if err = ctx.Err(); err != nil {
		return
	}
	if key == "" {
		return "", command.ErrInvalid
	}
	sum := sha256.Sum256(data)
	version = hex.EncodeToString(sum[:])
	file, err := os.CreateTemp(o.Root, ".pending-")
	if err != nil {
		return "", command.ErrUnavailable
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err = file.Write(data); err != nil {
		return "", command.ErrUnavailable
	}
	if err = file.Sync(); err != nil {
		return "", command.ErrUnavailable
	}
	if err = file.Close(); err != nil {
		return "", command.ErrUnavailable
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	if err = os.Link(file.Name(), o.path(key)); err != nil {
		if !os.IsExist(err) {
			return "", command.ErrUnavailable
		}
		old, failure := os.ReadFile(o.path(key))
		if failure != nil || !bytes.Equal(old, data) {
			return "", command.ErrConflict
		}
	}
	directory, err := os.Open(o.Root)
	if err != nil {
		return "", command.ErrUnavailable
	}
	defer directory.Close()
	if err = directory.Sync(); err != nil {
		return "", command.ErrUnavailable
	}
	return version, nil
}

// Open 只打开摘要匹配的不可变对象版本；返回文件由调用方关闭。
func (o *Objects) Open(ctx context.Context, key, version string) (out io.ReadCloser, err error) {
	defer completed(o.Logger, "object_open", time.Now(), &err)
	if err = ctx.Err(); err != nil {
		return
	}
	if key == "" || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(version) {
		return nil, command.ErrUnavailable
	}
	isBanner := strings.HasPrefix(key, "banner-asset-images/")
	file, err := os.Open(o.path(key))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && isBanner {
			return nil, errors.Join(command.ErrUnavailable, imageinput.ErrStoredImageInvalid)
		}
		return nil, command.ErrUnavailable
	}
	// 只把摘要匹配的对象交给领域层；领域层继续执行各自的读取预算和处理规则。
	digest := sha256.New()
	var source io.Reader = file
	if isBanner {
		// 在摘要计算前约束读取，避免损坏的大对象占满列表的检查队列。
		source = io.LimitReader(objectContextReader{ctx, file}, imageinput.BannerAssetMaxBytes+1)
	}
	count, copyErr := io.Copy(digest, source)
	if copyErr != nil || isBanner && ctx.Err() != nil {
		file.Close()
		return nil, command.ErrUnavailable
	}
	if hex.EncodeToString(digest.Sum(nil)) != version || isBanner && count > imageinput.BannerAssetMaxBytes {
		file.Close()
		if isBanner {
			return nil, errors.Join(command.ErrUnavailable, imageinput.ErrStoredImageInvalid)
		}
		return nil, command.ErrUnavailable
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		file.Close()
		return nil, command.ErrUnavailable
	}
	return file, nil
}

type objectContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r objectContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

// Unavailable 表示微信身份交换未配置，不制造登录身份。
type Unavailable struct{ Logger *zap.Logger }

// Exchange 明确返回微信适配未配置，不制造登录身份。
func (u Unavailable) Exchange(context.Context, string) (out []byte, err error) {
	defer completed(u.Logger, "wechat_unconfigured", time.Now(), &err)
	return nil, command.ErrUnavailable
}
