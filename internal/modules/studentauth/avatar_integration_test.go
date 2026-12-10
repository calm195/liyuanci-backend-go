package studentauth_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/png"
	"sync/atomic"
	"testing"
	"time"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/studentauth"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

type avatarFixture struct {
	reviewing   atomic.Bool
	puts        atomic.Int64
	unavailable atomic.Bool
	entered     chan struct{}
	resume      chan struct{}
	width       atomic.Int64
	height      atomic.Int64
}

func (f *avatarFixture) Scan(context.Context, []byte, string) (bool, error) {
	return true, nil
}

func (f *avatarFixture) PutAvatar(ctx context.Context, _ string, data []byte) (string, error) {
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	f.width.Store(int64(config.Width))
	f.height.Store(int64(config.Height))
	if f.puts.Add(1) == 1 {
		close(f.entered)
		select {
		case <-f.resume:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if f.unavailable.Load() {
		return "", command.ErrUnavailable
	}
	digest := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}

func (f *avatarFixture) AvatarURL(_ context.Context, key string) (string, error) {
	return "https://synthetic.invalid/" + key, nil
}

func avatarPNG(t *testing.T, c color.Color) []byte {
	t.Helper()
	pixels := image.NewRGBA(image.Rect(0, 0, 32, 32))
	pixels.Set(0, 0, c)
	var data bytes.Buffer
	if err := png.Encode(&data, pixels); err != nil {
		t.Fatal(err)
	}
	return testconfig.ImageUploadFixture(data.Bytes())
}

func testAvatarCommands(t *testing.T, service *studentauth.Service, fixture *avatarFixture, user studentauth.Session) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	first := avatarPNG(t, color.RGBA{R: 255, A: 255})
	second := avatarPNG(t, color.RGBA{B: 255, A: 255})
	upload := func(key string, version int64, data []byte) (studentauth.Me, error) {
		return service.UploadAvatar(ctx, user.Token, key, "", version, "image/png", bytes.NewReader(data))
	}

	// 过小图片须在预约和外部上传之前明确拒绝。
	var tiny bytes.Buffer
	if err := png.Encode(&tiny, image.NewRGBA(image.Rect(0, 0, 20, 20))); err != nil {
		t.Fatal(err)
	}
	if _, err := upload("avatar-tiny", user.Me.Version, testconfig.ImageUploadFixture(tiny.Bytes())); !errors.Is(err, command.ErrInvalid) || fixture.puts.Load() != 0 {
		t.Fatal("过小头像未拒绝", err)
	}

	fixture.reviewing.Store(true)
	if _, err := upload("avatar-first", user.Me.Version, first); !errors.Is(err, command.ErrMediaReviewPending) || fixture.puts.Load() != 0 {
		t.Fatal("待微信回调的头像被安装", err)
	}
	fixture.reviewing.Store(false)

	type result struct {
		me  studentauth.Me
		err error
	}
	done := make(chan result, 1)
	go func() {
		me, err := upload("avatar-first", user.Me.Version, first)
		done <- result{me, err}
	}()
	select {
	case <-fixture.entered:
	case out := <-done:
		t.Fatalf("写入没有取得上传预约：%v", out.err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := upload("avatar-first", user.Me.Version, first); !errors.Is(err, command.ErrConflict) {
		t.Fatalf("同键并发必须等待预约完成：%v", err)
	}
	close(fixture.resume)
	out := <-done
	if out.err != nil || out.me.AvatarID == nil || out.me.AvatarURL == "" || out.me.Version != user.Me.Version+1 {
		t.Fatalf("安装头像失败：%v", out.err)
	}
	replay, err := upload("avatar-first", user.Me.Version, first)
	if err != nil || replay.AvatarID == nil || *replay.AvatarID != *out.me.AvatarID || fixture.puts.Load() != 1 {
		t.Fatalf("已提交头像的重放产生外部写入：%v", err)
	}
	fixture.unavailable.Store(true)
	if _, err = upload("avatar-retry", out.me.Version, second); !errors.Is(err, command.ErrUnavailable) {
		t.Fatalf("外部写入故障未映射为不可用：%v", err)
	}
	current, err := service.Current(ctx, user.Token, "")
	if err != nil || current.AvatarID == nil || *current.AvatarID != *out.me.AvatarID || current.Version != out.me.Version {
		t.Fatalf("外部失败覆盖当前头像：%v", err)
	}
	fixture.unavailable.Store(false)
	updated, err := upload("avatar-retry", current.Version, second)
	if err != nil || updated.AvatarID == nil || *updated.AvatarID == *current.AvatarID {
		t.Fatalf("同键重试未安装新头像：%v", err)
	}
	var large bytes.Buffer
	if err := png.Encode(&large, image.NewRGBA(image.Rect(0, 0, 800, 400))); err != nil {
		t.Fatal(err)
	}
	updated, err = upload("avatar-large", updated.Version, testconfig.ImageUploadFixture(large.Bytes()))
	if err != nil || fixture.width.Load() != 256 || fixture.height.Load() != 128 {
		t.Fatal("头像未按展示尺寸保存", err, fixture.width.Load(), fixture.height.Load())
	}
	removed, err := service.DeleteAvatar(ctx, user.Token, "avatar-remove", "", updated.Version)
	if err != nil || removed.AvatarID != nil || removed.AvatarURL != "" || removed.Version != updated.Version+1 {
		t.Fatalf("恢复默认头像失败：%v", err)
	}
}
