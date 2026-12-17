package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

type stagedMediaFixture struct {
	key       string
	data      []byte
	reads     int
	policyErr error
	readErr   error
}

func (f *stagedMediaFixture) MediaUploadPolicy(_ context.Context, key string, size int64, from, until time.Time) (string, map[string]string, error) {
	f.key = key
	if size != imageinput.MinUploadBytes || until.Sub(from) != 5*time.Minute {
		return "", nil, command.ErrInvalid
	}
	if f.policyErr != nil {
		return "", nil, f.policyErr
	}
	return "https://synthetic-1234567890.cos.ap-shanghai.myqcloud.com", map[string]string{"key": key}, nil
}

func (f *stagedMediaFixture) ReadMediaUpload(_ context.Context, key string, _ int64) ([]byte, error) {
	f.reads++
	if key != f.key {
		return nil, command.ErrNotFound
	}
	if f.readErr != nil {
		return nil, f.readErr
	}
	return bytes.Clone(f.data), nil
}

func TestMediaUploadConfirmsOnlyBoundStagingObject(t *testing.T) {
	file := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, imageinput.MinUploadBytes-8)...)
	store := &stagedMediaFixture{data: file}
	router := gin.New()
	revoked := false
	var reserved string
	var denyReservation bool
	MediaUploads{
		ReserveStudent: func(_ context.Context, token, _, purpose, key string, until time.Time) error {
			if denyReservation {
				return command.ErrUnavailable
			}
			if token != "student" || purpose != "wish" || time.Until(until) < 4*time.Minute {
				t.Fatal("预约信息错误")
			}
			reserved = key
			return nil
		},
		Store: store, Key: []byte("synthetic-media-ticket-secret"),
		Allow: func(context.Context, string) (bool, error) { return true, nil },
	}.Register(router, func(_ context.Context, _, _, scope string) error {
		if scope != "student" || revoked {
			return command.ErrForbidden
		}
		return nil
	})
	const target = "/api/v1/wish-images"
	const prepare = "/api/v1/media-upload-intents"
	published := 0
	router.POST(target, func(c *gin.Context) {
		published++
		data, media, err := readImageUpload(c, 4<<20)
		if err != nil || media != "image/png" || !bytes.Equal(data, file) {
			t.Errorf("原入口未收到约定文件，类型 %q，长度 %d，错误 %v", media, len(data), err)
		}
		c.Status(http.StatusCreated)
	})
	send := func(path, token, key, ticket, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", key)
		request.Header.Set("X-Media-Upload-Ticket", ticket)
		out := httptest.NewRecorder()
		router.ServeHTTP(out, request)
		return out
	}
	input := mediaUploadInput{Target: target, Method: "POST", Name: "image", Media: "application/octet-stream", Size: 2048}
	if raw, _ := json.Marshal(input); send(prepare, "student", "attempt", "", string(raw)).Code != http.StatusBadRequest || store.key != "" {
		t.Fatal("2048 字节请求获得了直传授权")
	}
	input.Size = int64(len(file))
	raw, _ := json.Marshal(input)
	denyReservation = true
	if send(prepare, "student", "attempt", "", string(raw)).Code != 503 || store.key != "" {
		t.Fatal("预约失败仍签发上传授权")
	}
	denyReservation = false
	response := send(prepare, "student", "attempt", "", string(raw))
	var result struct{ Data struct{ Ticket string } }
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil || result.Data.Ticket == "" ||
		reserved != store.key || !strings.HasPrefix(store.key, "media-staging/") || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("未收到可用预约", response.Code, response.Body.String())
	}
	ticket := result.Data.Ticket
	for _, attempt := range []struct{ path, token, key, body string }{
		{target, "another-session", "attempt", ""},
		{target, "student", "another-key", ""},
		{"/api/v1/me/whispers/images", "student", "attempt", ""},
		{target, "student", "attempt", "[]"},
		{"/api/v1/me/student-card-assets", "student", "attempt", ""},
	} {
		if response = send(attempt.path, attempt.token, attempt.key, ticket, attempt.body); response.Code < 400 {
			t.Errorf("确认越过了绑定条件，结果 %d", response.Code)
		}
	}
	revoked = true
	if response = send(target, "student", "attempt", ticket, ""); response.Code != http.StatusForbidden || store.reads != 0 || published != 0 {
		t.Fatal("撤权或篡改后仍读取或触发了业务写入")
	}
	revoked = false
	store.data = file[:len(file)-1]
	if response = send(target, "student", "attempt", ticket, ""); response.Code != http.StatusBadRequest || published != 0 {
		t.Fatal("长度变化的对象到达正式上传入口")
	}
	store.data = file
	if response = send(target, "student", "attempt", ticket, "{}"); response.Code != http.StatusCreated || store.reads != 2 || published != 1 {
		t.Fatal("有效确认未进入正式上传入口", response.Code, response.Body.String())
	}
}

func TestMediaUploadPreservesRouteContracts(t *testing.T) {
	for _, tc := range []struct {
		method, target, name, value, scope string
		size                               int64
		allowed                            bool
	}{
		{"POST", "/api/v1/me/avatar", "photo", "2", "avatar", 2049, true},
		{"POST", "/api/v1/me/avatar", "photo", "0", "avatar", 2049, false},
		{"PUT", "/api/v1/admin/resource-submission-qr?expected_version=0", "qr.png", "", "resource", 2049, true},
		{"PUT", "/api/v1/admin/resource-submission-qr?expected_version=0", "qr.png", "", "resource", 2048, false},
		{"POST", "/api/v1/admin/resource-files", "paper.PDF", "", "resource", 2048, true},
		{"POST", "/api/v1/admin/resource-files", "photo.PNG", "", "resource", 2048, false},
		{"POST", "/api/v1/admin/random-profiles/avatars", "avatar.png", "校园头像", "random_avatar", 2049, true},
		{"POST", "/api/v1/admin/random-profiles/avatars/aa3a849a-93d1-4851-b130-a561ff2f60e3/image", "avatar.png", "1", "random_avatar", 2049, true},
		{"POST", bannerAssetUploadPath, "banner.png", "校园首页", "banner_asset", 2049, true},
		{"POST", bannerAssetUploadPath, "banner.png", "  ", "banner_asset", 2049, false},
		{"POST", bannerAssetUploadPath, "banner.png", strings.Repeat("字", 121), "banner_asset", 2049, false},
		{"POST", bannerAssetUploadPath + "/aa3a849a-93d1-4851-b130-a561ff2f60e3/versions", "banner.png", "2", "banner_asset", 2049, true},
		{"POST", bannerAssetUploadPath + "/aa3a849a-93d1-4851-b130-a561ff2f60e3/versions", "banner.png", "0", "banner_asset", 2049, false},
		{"POST", bannerAssetUploadPath + "/aa3a849a-93d1-4851-b130-a561ff2f60e3/versions?other=1", "banner.png", "2", "", 2049, false},
		{"POST", bannerAssetUploadPath + "/00000000-0000-0000-0000-000000000000/versions", "banner.png", "2", "", 2049, false},
		{"POST", "/api/v1/me/student-card-assets", "student.png", "", "", 2049, false},
	} {
		route := mediaUploadTarget(tc.method, tc.target)
		input := mediaUploadInput{Target: tc.target, Method: tc.method, Size: tc.size, Name: tc.name, Media: "application/octet-stream", FormValue: tc.value}
		if route.Scope != tc.scope || route.valid(input) != tc.allowed {
			t.Errorf("%s %s 的预约校验错误", tc.method, tc.target)
		}
	}
}

func TestMediaUploadBannerRecoveryAndSwitch(t *testing.T) {
	data := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, imageinput.MinUploadBytes-8)...)
	const replacement = bannerAssetUploadPath + "/aa3a849a-93d1-4851-b130-a561ff2f60e3/versions"
	for _, tc := range []struct{ target, field, value string }{
		{bannerAssetUploadPath, "title", "校园活动"},
		{replacement, "expected_version", "2"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			store := &stagedMediaFixture{data: data}
			uploads := MediaUploads{
				Store: store, Key: []byte("synthetic-media-ticket-secret"),
				Allow: func(context.Context, string) (bool, error) { return true, nil },
			}
			published := 0
			newRouter := func(disabled bool) *gin.Engine {
				router := gin.New()
				uploads.PreparationDisabled = disabled
				uploads.Register(router, func(_ context.Context, token, _, scope string) error {
					if scope != "banner_asset" {
						t.Fatal("素材预约使用了错误岗位范围")
					}
					if token != "banner-operator" && token != "another-banner-operator" {
						return command.ErrForbidden
					}
					return nil
				})
				router.POST(tc.target, func(c *gin.Context) {
					published++
					form, media, received, err := readImageMultipart(c, tc.field, 480, 4<<20)
					if err != nil || form != tc.value || media != "image/png" || !bytes.Equal(received, data) {
						t.Error("正式素材入口未收到原始表单", form, media, err)
					}
					c.Status(http.StatusCreated)
				})
				return router
			}
			send := func(router *gin.Engine, path, token, ticket, body string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Idempotency-Key", "banner-upload")
				if ticket != "" {
					req.Header.Set("X-Media-Upload-Ticket", ticket)
				}
				out := httptest.NewRecorder()
				router.ServeHTTP(out, req)
				return out
			}
			assertFailure := func(out *httptest.ResponseRecorder, status int, code string) {
				t.Helper()
				var result struct {
					Code string `json:"error_code"`
				}
				if out.Code != status || json.Unmarshal(out.Body.Bytes(), &result) != nil || result.Code != code || published != 0 {
					t.Fatalf("收到 %d %s，业务入口触发 %d 次，预期 %d %s", out.Code, out.Body, published, status, code)
				}
			}
			const prepare = "/api/v1/admin/media-upload-intents"
			const operator = "banner-operator"
			input := mediaUploadInput{Target: tc.target, Method: http.MethodPost, Size: int64(len(data)), Name: "banner.png", Media: "image/png", FormValue: tc.value}
			raw, _ := json.Marshal(input)
			router := newRouter(false)
			assertFailure(send(router, prepare, "ordinary-operator", "", string(raw)), http.StatusForbidden, "FORBIDDEN")
			store.policyErr = command.ErrUnavailable
			assertFailure(send(router, prepare, operator, "", string(raw)), http.StatusServiceUnavailable, "MEDIA_UPLOAD_DIRECT_UNAVAILABLE")
			store.policyErr = nil
			response := send(router, prepare, operator, "", string(raw))
			var result struct{ Data struct{ Ticket string } }
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil || result.Data.Ticket == "" {
				t.Fatal("素材预约失败", response.Code, response.Body)
			}
			ticket := result.Data.Ticket
			store.readErr = command.ErrNotFound
			assertFailure(send(router, tc.target, operator, ticket, ""), http.StatusNotFound, "MEDIA_UPLOAD_STAGING_MISSING")
			store.readErr = command.ErrUnavailable
			assertFailure(send(router, tc.target, operator, ticket, ""), http.StatusServiceUnavailable, "MEDIA_UPLOAD_DIRECT_UNAVAILABLE")
			store.readErr = nil

			expired, _ := json.Marshal(mediaUploadTicket{input, time.Now().Add(-time.Minute).Unix()})
			expiredTicket := base64.RawURLEncoding.EncodeToString(expired) + "." +
				uploads.objectMAC(operator, "ticket\x00banner-upload", expired)
			assertFailure(send(router, tc.target, "another-banner-operator", expiredTicket, ""), http.StatusBadRequest, "VALIDATION_FAILED")
			assertFailure(send(router, tc.target, operator, expiredTicket, ""), http.StatusServiceUnavailable, "MEDIA_UPLOAD_TICKET_EXPIRED")

			router = newRouter(true)
			if got := send(router, prepare, operator, "", string(raw)).Code; got != http.StatusNotFound {
				t.Fatalf("关闭新预约后返回 %d", got)
			}
			if out := send(router, tc.target, operator, ticket, ""); out.Code != http.StatusCreated || published != 1 {
				t.Fatal("关闭新预约后无法确认原预约", out.Code, out.Body)
			}
		})
	}
}
