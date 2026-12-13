package local

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// TestLocalKeyIsolation 追溯 T008/T011/T014、REQ-002/018：密钥实际包裹、用途隔离、篡改和取消失败关闭。
func TestLocalKeyIsolation(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	keys := &IdentityKeys{bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32), zap.New(core)}
	ctx := context.Background()
	secret := bytes.Repeat([]byte{3}, 32)
	ref, wrapped, err := keys.Wrap(ctx, secret)
	if err != nil || bytes.Contains(wrapped, secret) {
		t.Fatal("包裹失败或泄漏原始密钥")
	}
	plain, err := keys.Unwrap(ctx, ref, wrapped)
	if err != nil || !bytes.Equal(secret, plain) {
		t.Fatal("密钥往返失败")
	}
	wrapped[len(wrapped)-1] ^= 1
	if _, err = keys.Unwrap(ctx, ref, wrapped); err == nil {
		t.Fatal("篡改未拒绝")
	}
	if _, err = keys.Unwrap(ctx, "unknown", wrapped); err == nil {
		t.Fatal("未知引用未拒绝")
	}
	a, _ := keys.Digest(ctx, "local-lookup-v1", "openid", secret)
	b, _ := keys.Digest(ctx, "local-lookup-v1", "student_number", secret)
	if bytes.Equal(a, b) {
		t.Fatal("检索用途未隔离")
	}
	if _, err = keys.Digest(ctx, "unknown", "openid", secret); err == nil {
		t.Fatal("未知检索引用未拒绝")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err = keys.Wrap(canceled, secret); err == nil {
		t.Fatal("取消未拒绝")
	}
	if logs.FilterField(zap.String("result", "failure")).Len() < 3 {
		t.Fatal("缺少失败完成日志")
	}
}

// TestBannerObjectReadBudget 验证摘要正确的大文件仍受轮播限制，普通加密对象行为保持。
func TestBannerObjectReadBudget(t *testing.T) {
	objects := &Objects{Root: t.TempDir(), Logger: zap.NewNop()}
	ctx := context.Background()
	data := bytes.Repeat([]byte{7}, imageinput.BannerAssetMaxBytes+1)
	for _, tc := range []struct {
		key  string
		size int
		want error
	}{
		{"banner-asset-images/oversized", len(data), imageinput.ErrStoredImageInvalid},
		{"banner-asset-images/boundary", len(data) - 1, nil},
		{"wish-images/legacy", len(data), nil},
	} {
		version, err := objects.PutOnce(ctx, tc.key, data[:tc.size])
		if err != nil {
			t.Fatal(err)
		}
		r, err := objects.Open(ctx, tc.key, version)
		if !errors.Is(err, tc.want) {
			t.Fatalf("读取 %s，错误 %v，预期 %v", tc.key, err, tc.want)
		}
		if r != nil {
			r.Close()
		}
	}
}

// TestObjectsPublishAtomically 追溯 T011/REQ-002/018：并发幂等、不可覆盖、精确版本、路径隔离及失败日志。
func TestObjectsPublishAtomically(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	objects := &Objects{t.TempDir(), zap.New(core)}
	ctx := context.Background()
	data := []byte("encrypted-only")
	var group sync.WaitGroup
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			if _, err := objects.PutOnce(ctx, "../../escape", data); err != nil {
				t.Error(err)
			}
		}()
	}
	group.Wait()
	version, err := objects.PutOnce(ctx, "../../escape", data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = objects.PutOnce(ctx, "../../escape", []byte("different")); err == nil {
		t.Fatal("覆盖未拒绝")
	}
	reader, err := objects.Open(ctx, "../../escape", version)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(reader)
	reader.Close()
	if !bytes.Equal(data, got) {
		t.Fatal("对象读取错误")
	}
	if _, err = objects.Open(ctx, "../../escape", string(bytes.Repeat([]byte{'0'}, 64))); err == nil {
		t.Fatal("版本不匹配未拒绝")
	}
	files, _ := os.ReadDir(objects.Root)
	if len(files) != 1 {
		t.Fatal("残留临时文件")
	}
	if logs.FilterField(zap.String("result", "failure")).Len() != 2 {
		t.Fatal("缺少失败完成日志")
	}
}
