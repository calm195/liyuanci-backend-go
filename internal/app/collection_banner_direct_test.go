package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/collectionevent"
)

type bannerStagingObjects map[string][]byte

func (bannerStagingObjects) MediaUploadPolicy(_ context.Context, key string, _ int64, _, _ time.Time) (string, map[string]string, error) {
	return "https://synthetic-1234567890.cos.ap-shanghai.myqcloud.com", map[string]string{"key": key}, nil
}

func (objects bannerStagingObjects) ReadMediaUpload(_ context.Context, key string, _ int64) ([]byte, error) {
	if data, ok := objects[key]; ok {
		return bytes.Clone(data), nil
	}
	return nil, command.ErrNotFound
}

func checkBannerDirectUpload(t *testing.T, db *gorm.DB, service *collectionevent.Service, operator, activityOperator string) {
	t.Helper()
	scanner := &bannerTestScanner{}
	service.SetBannerMedia(&local.Objects{Root: t.TempDir(), Logger: zap.NewNop()}, scanner)
	staging := bannerStagingObjects{}
	router := httpapi.New(zap.NewNop(), nil)
	httpapi.MediaUploads{
		Store: staging,
		Key:   bytes.Repeat([]byte{84}, 32),
		Allow: func(context.Context, string) (bool, error) { return true, nil },
	}.Register(router, func(ctx context.Context, token, _, scope string) error {
		if scope != "banner_asset" {
			return command.ErrForbidden
		}
		return service.AuthorizeBannerUpload(ctx, token)
	})
	httpapi.RegisterCollectionEvents(router, service)

	call := func(path, token, key, ticket, media string, data []byte, status int) []byte {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Idempotency-Key", key)
		if media != "" {
			request.Header.Set("Content-Type", media)
		}
		if ticket != "" {
			request.Header.Set("X-Media-Upload-Ticket", ticket)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s 返回 %d，预期 %d：%s", path, response.Code, status, response.Body)
		}
		return response.Body.Bytes()
	}
	decode := func(data []byte, out any) {
		t.Helper()
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatal(err)
		}
	}
	const intentions = "/api/v1/admin/media-upload-intents"
	reserve := func(path, key, value string, data []byte) (ticket, objectKey string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"target": path, "method": "POST", "name": "banner.jpg",
			"media": "image/jpeg", "size": len(data), "value": value,
		})
		if err != nil {
			t.Fatal(err)
		}
		call(intentions, activityOperator, key, "", "application/json", body, http.StatusForbidden)
		var result struct {
			Data struct {
				Ticket string            `json:"ticket"`
				Fields map[string]string `json:"fields"`
			} `json:"data"`
		}
		decode(call(intentions, operator, key, "", "application/json", body, http.StatusOK), &result)
		return result.Data.Ticket, result.Data.Fields["key"]
	}
	parseAsset := func(body []byte) collectionevent.LibraryAsset {
		t.Helper()
		var result struct {
			Data collectionevent.LibraryAsset `json:"data"`
		}
		decode(body, &result)
		return result.Data
	}
	const create = "/api/v1/admin/home/banner-assets"
	raw := communityTestJPEG(t, 252, 1500, 1000, 90)
	key := uuid.NewString()
	ticket, objectKey := reserve(create, key, "素材直传回退验收", raw)
	staging[objectKey] = raw
	original := parseAsset(call(create, operator, key, ticket, "", nil, http.StatusCreated))
	scanner.fail = true
	if replayed := parseAsset(call(create, operator, key, ticket, "", nil, http.StatusCreated)); replayed != original || original.Version != 1 {
		t.Fatalf("直传丢响应后未返回原素材回执：%+v / %+v", original, replayed)
	}
	scanner.fail = false

	replace := create + "/" + original.ID + "/versions"
	replaceKey := uuid.NewString()
	expected := strconv.FormatInt(original.Version, 10)
	ticket, objectKey = reserve(replace, replaceKey, expected, raw)
	var missing struct {
		ErrorCode string `json:"error_code"`
	}
	decode(call(replace, operator, replaceKey, ticket, "", nil, http.StatusNotFound), &missing)
	if missing.ErrorCode != "MEDIA_UPLOAD_STAGING_MISSING" {
		t.Fatalf("暂存缺失应允许中转：%s", missing.ErrorCode)
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("expected_version", expected); err != nil {
		t.Fatal(err)
	}
	part, err := form.CreateFormFile("file", "banner.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	replaced := parseAsset(call(replace, operator, replaceKey, "", form.FormDataContentType(), body.Bytes(), http.StatusCreated))
	if replaced.ID != original.ID || replaced.Version != original.Version+1 {
		t.Fatalf("同键中转未生成预期素材版本：%+v", replaced)
	}
	staging[objectKey] = raw
	scanner.fail = true
	if replayed := parseAsset(call(replace, operator, replaceKey, ticket, "", nil, http.StatusCreated)); replayed != replaced {
		t.Fatalf("已回退中转的请求再次确认时未返回原回执：%+v / %+v", replaced, replayed)
	}
	for _, receiptKey := range []string{key, replaceKey} {
		var count int64
		hash := sha256.Sum256([]byte(receiptKey))
		if err := db.Model(&entity.CommandReceipt{}).Where("key_hash=?", hash[:]).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("每次逻辑上传应只有一个持久回执：数量 %d，错误 %v", count, err)
		}
	}
}
