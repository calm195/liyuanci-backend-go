package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/studentauth"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

// studentStaging 只模拟私有暂存，计数用于断言被拒请求没有取得写入授权。
type studentStaging struct {
	signed  int
	objects map[string][]byte
}

func (s *studentStaging) MediaUploadPolicy(_ context.Context, key string, _ int64, _, _ time.Time) (string, map[string]string, error) {
	s.signed++
	return "https://media.example.test", map[string]string{"key": key}, nil
}

func (s *studentStaging) ReadMediaUpload(_ context.Context, key string, _ int64) ([]byte, error) {
	if data, ok := s.objects[key]; ok {
		return bytes.Clone(data), nil
	}
	return nil, command.ErrNotFound
}

func checkStudentImageAdmission(t *testing.T, db *gorm.DB, cfg command.Config, wishes *wish.Service, whispers *whisper.Service, account, token string, data []byte) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	log := zap.NewNop()
	auth, err := studentauth.New(db, log, unavailable{}, unavailable{}, unavailable{}, studentauth.Config{
		Command: cfg, SessionKey: bytes.Repeat([]byte{85}, 32), SessionTTL: time.Hour, ExchangeTTL: time.Minute, Wishes: true,
	})
	must(err)
	staging := &studentStaging{objects: map[string][]byte{}}
	services := serviceSet{auth: auth, wishes: wishes, avatars: true}
	makeRouter := func(disabled bool) http.Handler {
		router := httpapi.New(log, nil)
		content := &PublicContentOptions{}
		services.registerMediaUploads(router, ServiceDependencies{
			PublicContent: content,
			MediaUploads: &httpapi.MediaUploads{
				Store: staging, Key: bytes.Repeat([]byte{86}, 32), PreparationDisabled: disabled,
				Allow: func(context.Context, string) (bool, error) { return true, nil },
			},
		})
		content.attachWhisper(whispers)
		must(httpapi.RegisterWishImages(router, wishes))
		httpapi.RegisterWhisperImages(router, whispers, nil)
		return router
	}
	router, stopped := makeRouter(false), makeRouter(true)
	type result struct {
		Data struct {
			ID     string
			Fields map[string]string
			Ticket string
		}
		ErrorCode string `json:"error_code"`
	}
	call := func(r http.Handler, path, key, ticket string, raw []byte, status int) result {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("Content-Type", "application/json")
		if ticket != "" {
			req.Header.Set("X-Media-Upload-Ticket", ticket)
		}
		response := httptest.NewRecorder()
		r.ServeHTTP(response, req)
		var out result
		if response.Code != status || json.Unmarshal(response.Body.Bytes(), &out) != nil {
			t.Fatalf("%s 得到 %d，预期 %d", path, response.Code, status)
		}
		return out
	}
	reservations := func() []entity.StudentMediaReservation {
		t.Helper()
		var rows []entity.StudentMediaReservation
		must(db.Where("owner_id=?", account).Order("id").Find(&rows).Error)
		return rows
	}
	prepare := func(path, key, rejection string) string {
		t.Helper()
		input := map[string]any{"target": path, "method": "POST", "size": len(data), "name": "fixture.png", "media": "image/png"}
		if path == "/api/v1/me/avatar" {
			input["value"] = "1"
		}
		raw, err := json.Marshal(input)
		must(err)
		const endpoint = "/api/v1/media-upload-intents"
		if rejection != "" {
			before, signed := reservations(), staging.signed
			out := call(router, endpoint, key, "", raw, 403)
			if out.ErrorCode != rejection || out.Data.Ticket != "" || staging.signed != signed || !slices.Equal(before, reservations()) {
				t.Fatal("拒绝签发时不应写入或续期预约、签发凭据", path, out.ErrorCode)
			}
			return ""
		}
		out := call(router, endpoint, key, "", raw, 200)
		if out.Data.Ticket == "" || out.Data.Fields["key"] == "" {
			t.Fatal("缺少直传凭据")
		}
		staging.objects[out.Data.Fields["key"]] = data
		return out.Data.Ticket
	}
	setPolicy := func(wishRequired, whisperRequired bool) {
		t.Helper()
		must(db.Exec("UPDATE public.content_publishing_policy SET wish_requires_verification=?,whisper_requires_verification=? WHERE id=1", wishRequired, whisperRequired).Error)
	}
	t.Cleanup(func() { setPolicy(true, true) })
	const wishPath, whisperPath = "/api/v1/wish-images", "/api/v1/me/whispers/images"
	prepare("/api/v1/me/avatar", uuid.NewString(), "")
	for _, path := range []string{wishPath, whisperPath} {
		other := whisperPath
		if path == whisperPath {
			other = wishPath
		}
		setPolicy(path != wishPath, path != whisperPath)
		prepare(other, uuid.NewString(), "VERIFICATION_REQUIRED")
		key := uuid.NewString()
		ticket := prepare(path, key, "")
		receipt := call(router, path, key, ticket, nil, 200)
		setPolicy(true, true)
		prepare(path, key, "VERIFICATION_REQUIRED")
		// 停签后原确认请求仍可按原键查验。策略收紧不能把已成功的请求当作新写入。
		replay := call(stopped, path, key, ticket, nil, 200)
		if receipt.Data.ID == "" || receipt.Data.ID != replay.Data.ID {
			t.Fatal("原键确认未复用已受理的图片")
		}
	}

	must(db.Model(&entity.Account{}).Where("id=?", account).Update("verification", "verified").Error)
	for _, kind := range []string{"mute", "ban"} {
		keys := map[string]string{wishPath: uuid.NewString(), whisperPath: uuid.NewString()}
		tickets := map[string]string{}
		for path, key := range keys {
			tickets[path] = prepare(path, key, "")
		}
		start := time.Now().Add(-time.Minute)
		penalty := entity.Penalty{
			ID: uuid.NewString(), AccountID: account, ActionKind: kind, Level: "severe",
			ViolationRef: uuid.NewString(), ContentVersion: 1, StartsAt: start, ReasonRef: uuid.NewString(),
		}
		if kind == "mute" {
			end := start.Add(168 * time.Hour)
			penalty.Level, penalty.EndsAt = "general", &end
		}
		must(db.Create(&penalty).Error)
		for path, key := range keys {
			prepare(path, uuid.NewString(), "FORBIDDEN")
			prepare(path, key, "FORBIDDEN")
			call(router, path, key, tickets[path], nil, 403)
		}
		must(db.Model(&penalty).Update("revoked_at", time.Now()).Error)
	}
}
