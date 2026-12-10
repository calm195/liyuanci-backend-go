package resourceplaza_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

type submissionQRReadPause struct {
	started chan struct{}
	resume  chan struct{}
}

type submissionQRObjectsFixture struct {
	local.Objects
	failWrites atomic.Bool
	pauseRead  atomic.Pointer[submissionQRReadPause]
}

func (f *submissionQRObjectsFixture) PutOnce(ctx context.Context, key string, data []byte) (string, error) {
	if f.failWrites.Load() {
		return "", command.ErrUnavailable
	}
	return f.Objects.PutOnce(ctx, key, data)
}

func (f *submissionQRObjectsFixture) Open(ctx context.Context, key, version string) (io.ReadCloser, error) {
	if pause := f.pauseRead.Swap(nil); pause != nil {
		close(pause.started)
		select {
		case <-pause.resume:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return f.Objects.Open(ctx, key, version)
}

// exerciseSubmissionQR 使用真实受限数据库角色、会话和公开图片接口验证替换及幂等。
func exerciseSubmissionQR(t *testing.T, server *httptest.Server, db *gorm.DB, service *resourceplaza.Service, objects *submissionQRObjectsFixture, operator, super, crisis, student string) {
	t.Helper()
	const public = "/api/v1/resource-submission-qr"
	const admin = "/api/v1/admin/resource-submission-qr"
	request := func(method, path, token, key, mime string, data []byte, status int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		if mime != "" {
			req.Header.Set("Content-Type", mime)
		}
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s 状态 %d，应为 %d，读取错误 %v，响应 %q", method, path, res.StatusCode, status, err, raw)
		}
		return raw
	}
	meta := func(raw []byte, version int64) resourceplaza.SubmissionQR {
		t.Helper()
		var response struct{ Data resourceplaza.SubmissionQR }
		if err := json.Unmarshal(raw, &response); err != nil || response.Data.Version != version || (response.Data.ImageURL == nil) != (version == 0) {
			t.Fatalf("投稿二维码元数据错误：%s", raw)
		}
		return response.Data
	}
	meta(request("GET", public, "", "", "", nil, 200), 0)
	meta(request("GET", admin, operator, "", "", nil, 200), 0)
	request("GET", admin, "", "", "", nil, 401)
	request("GET", public+"/images/1", "", "", "", nil, 404)

	picture := image.NewGray(image.Rect(0, 0, 51, 51))
	picture.SetGray(10, 10, color.Gray{Y: 255})
	var first, second bytes.Buffer
	// 真实 PNG 大于普通 API 的 1 MiB 预算；补齐尾部至允许的上限后仍需能完整解码。
	large := image.NewGray(image.Rect(0, 0, 1100, 1024))
	random := rand.New(rand.NewPCG(1, 2))
	for i := range large.Pix {
		large.Pix[i] = byte(random.Uint32())
	}
	if err := png.Encode(&first, large); err != nil {
		t.Fatal(err)
	}
	if first.Len() <= 1<<20 || first.Len() > resourceplaza.SubmissionQRMaxBytes {
		t.Fatal("测试 PNG 未覆盖上传路由的独立字节预算")
	}
	first.Write(make([]byte, resourceplaza.SubmissionQRMaxBytes-first.Len()))
	picture.SetGray(20, 20, color.Gray{Y: 255})
	if err := jpeg.Encode(&second, picture, nil); err != nil {
		t.Fatal(err)
	}
	upload := func(originalVersion, token, key, mime string, data []byte, status int) []byte {
		t.Helper()
		return request("PUT", admin+"?expected_version="+originalVersion, token, key, mime, data, status)
	}
	upload("0", crisis, "denied", "image/png", first.Bytes(), 403)
	upload("0", student, "denied", "image/png", first.Bytes(), 403)
	upload("0", operator, "invalid", "image/png", []byte("并非图片"), 400)
	upload("0", operator, "invalid", "image/jpeg", first.Bytes(), 400)
	upload("0", operator, "invalid", "image/gif", first.Bytes(), 415)
	upload("0", operator, "invalid", "image/png", make([]byte, resourceplaza.SubmissionQRMaxBytes+1), 413)
	one := meta(upload("0", operator, "first", "image/png", first.Bytes(), 200), 1)
	meta(upload("0", operator, "first", "image/png", first.Bytes(), 200), 1)
	upload("0", operator, "first", "image/jpeg", testconfig.ImageUploadFixture(second.Bytes()), 409)
	upload("0", super, "stale", "image/jpeg", testconfig.ImageUploadFixture(second.Bytes()), 409)
	image1 := request("GET", *one.ImageURL, "", "", "", nil, 200)
	if _, err := png.Decode(bytes.NewReader(image1)); err != nil {
		t.Fatal(err)
	}
	two := meta(upload("1", super, "replace", "image/jpeg", testconfig.ImageUploadFixture(second.Bytes()), 200), 2)
	latest := meta(request("GET", public, "", "", "", nil, 200), 2)
	if *latest.ImageURL != *two.ImageURL {
		t.Fatal("公开元数据未切换到新版本")
	}
	request("GET", *one.ImageURL, "", "", "", nil, 404)
	image2 := request("GET", *two.ImageURL, "", "", "", nil, 200)
	if _, err := png.Decode(bytes.NewReader(image2)); err != nil || bytes.Equal(image1, image2) {
		t.Fatal("更换的 JPEG 未生成新的公开 PNG", err)
	}
	meta(upload("0", operator, "first", "image/png", first.Bytes(), 200), 2)
	objects.failWrites.Store(true)
	upload("2", operator, "failed-cos", "image/png", first.Bytes(), 503)
	objects.failWrites.Store(false)
	meta(request("GET", public, "", "", "", nil, 200), 2)
	var stored entity.ResourceSubmissionQR
	if err := db.Take(&stored).Error; err != nil || stored.ObjectKey == "" || stored.ObjectVersion == "" || len(stored.PNG) != 0 {
		t.Fatal("新二维码应从对象存储交付", err)
	}
	// 旧版本读取已开始，远端返回前发生替换，接口仍须拒绝交付旧图。
	pause := &submissionQRReadPause{started: make(chan struct{}), resume: make(chan struct{})}
	objects.pauseRead.Store(pause)
	readDone := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() {
		data, err := service.SubmissionQRImage(ctx, 2, "qr-test")
		if len(data) != 0 {
			t.Error("换版后仍返回旧二维码字节")
		}
		readDone <- err
	}()
	select {
	case <-pause.started:
	case <-ctx.Done():
		t.Fatal("旧二维码未进入对象读取")
	}
	// 两名运营同时基于同一版本保存，只允许一个新版本和一份操作审计。
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, token := range []string{super, operator} {
		go func() {
			<-start
			_, err := service.ReplaceSubmissionQR(context.Background(), token, "concurrent", "qr-test", 2, "image/png", bytes.NewReader(first.Bytes()))
			results <- err
		}()
	}
	close(start)
	left, right := <-results, <-results
	close(pause.resume)
	if err := <-readDone; !errors.Is(err, command.ErrNotFound) {
		t.Fatal("旧二维码请求没有在远端读取后复核版本", err)
	}
	if !((left == nil && errors.Is(right, command.ErrVersionConflict)) || (right == nil && errors.Is(left, command.ErrVersionConflict))) {
		t.Fatalf("同版本并发保存应只有一次成功：%v / %v", left, right)
	}
	meta(request("GET", public, "", "", "", nil, 200), 3)
	var audits int64
	if err := db.Table("public.resource_audits").Where("operation='submission_qr.replace'").Count(&audits).Error; err != nil || audits != 3 {
		t.Fatalf("应有三次独立上传审计，得到 %d，%v", audits, err)
	}
}
