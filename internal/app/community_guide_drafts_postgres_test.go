package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/guide"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/publishingpolicy"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

// TestPostgresCommunityGuideDrafts 校验双版本、私有配图及审核期资格。
func TestPostgresCommunityGuideDrafts(t *testing.T) {
	dsn := testconfig.Value("whisper_text_test_dsn")
	if dsn == "" {
		t.Skip("需隔离 PostgreSQL，由 make integration 启用")
	}
	db, _, _ := applicationDatabase(t, dsn)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	expect := func(err, target error) {
		t.Helper()
		if !errors.Is(err, target) {
			t.Fatalf("错误 %v，预期 %v", err, target)
		}
	}
	students := map[string]string{}
	createSession := func(role string) string {
		t.Helper()
		id, token := uuid.NewString(), uuid.NewString()
		hash := sha256.Sum256([]byte(token))
		session := entity.Session{ID: uuid.NewString(), TokenHash: hash[:], AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}
		if role == "" {
			must(db.Create(&entity.Account{ID: id, Nickname: "同学", Verification: "unverified"}).Error)
			session.AccountID, students[token] = &id, id
		} else {
			credential := "guide-test-" + id
			must(db.Create(&entity.AdminAccount{ID: id, LoginName: &credential, PasswordHash: &credential}).Error)
			must(db.Create(&entity.AdminRoleBinding{AdminID: id, Role: role}).Error)
			session.AdminID = &id
		}
		must(db.Create(&session).Error)
		return token
	}
	author, other := createSession(""), createSession("")
	reviewer, admin, moderator := createSession("review_operator"), createSession("super_admin"), createSession("crisis_operator")
	serviceConfig := command.Config{Timeout: 10 * time.Second, LockTimeout: 3 * time.Second, ReceiptTTL: time.Hour, MaxAttempts: 3}
	lookup := func(_ context.Context, token, _ string) (string, error) {
		if owner := students[token]; owner != "" {
			return owner, nil
		}
		return "", command.ErrUnauthenticated
	}
	service, err := guide.New(db, zap.NewNop(), serviceConfig, bytes.Repeat([]byte{62}, 32), lookup,
		nil, func(context.Context, string, string, int, []byte) error { return nil }, nil, false)
	must(err)
	picture := image.NewRGBA(image.Rect(0, 0, 100, 100))
	random := rand.New(rand.NewPCG(7, 19))
	for y := range 100 {
		for x := range 100 {
			picture.SetRGBA(x, y, color.RGBA{uint8(random.Uint32()), uint8(random.Uint32()), uint8(random.Uint32()), 255})
		}
	}
	var raw bytes.Buffer
	must(png.Encode(&raw, picture))
	upload := func() string {
		t.Helper()
		item, err := service.UploadImage(ctx, author, uuid.NewString(), "", "image/png", raw.Bytes())
		must(err)
		if item.Status != "ready" {
			t.Fatal("通过隔离审核适配器后仍不能送审", item)
		}
		return item.ID
	}
	a, b, c := upload(), upload(), upload()
	t.Run("攻略图片真实路由保留原图边界", func(t *testing.T) {
		router := httpapi.New(zap.NewNop(), nil)
		httpapi.RegisterGuides(router, service)
		const unrelated = "/api/v1/guide-images-control"
		router.POST(unrelated, func(c *gin.Context) {
			if _, err := io.Copy(io.Discard, c.Request.Body); err != nil {
				c.Status(http.StatusRequestEntityTooLarge)
				return
			}
			c.Status(http.StatusNoContent)
		})
		jpeg := communityTestJPEG(t, 11, 1100, 900, 90)
		largePixels := communityTestJPEG(t, 351, 4000, 4000, 25)
		if len(jpeg) >= 1<<20 || len(largePixels) >= guide.ImageMaxBytes {
			t.Fatalf("JPEG 测试样张大小 %d/%d", len(jpeg), len(largePixels))
		}
		for _, sample := range []struct {
			bytes     int
			image     []byte
			code      int
			errorCode string
		}{
			{1 << 20, jpeg, http.StatusOK, ""},
			{1353648, jpeg, http.StatusOK, ""},
			{guide.ImageMaxBytes, jpeg, http.StatusOK, ""},
			{guide.ImageMaxBytes + 1, jpeg, http.StatusBadRequest, "CONTENT_IMAGE_TOO_LARGE"},
			{len(largePixels), largePixels, http.StatusBadRequest, "CONTENT_IMAGE_NORMALIZED_TOO_LARGE"},
		} {
			var body bytes.Buffer
			form := multipart.NewWriter(&body)
			part, err := form.CreateFormFile("file", "guide.jpg")
			must(err)
			_, err = part.Write(sample.image)
			must(err)
			_, err = part.Write(make([]byte, sample.bytes-len(sample.image)))
			must(err)
			must(form.Close())
			req := httptest.NewRequest(http.MethodPost, "/api/v1/guide-images", &body)
			req.ContentLength = -1
			req.Header.Set("Content-Type", form.FormDataContentType())
			req.Header.Set("Idempotency-Key", uuid.NewString())
			req.Header.Set("Authorization", "Bearer "+author)
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			if res.Code != sample.code {
				t.Fatalf("上传 %d 字节，返回 %d %s，预期 %d", sample.bytes, res.Code, res.Body, sample.code)
			}
			if sample.code == http.StatusOK {
				var payload struct{ Data guide.Image }
				must(json.Unmarshal(res.Body.Bytes(), &payload))
				if payload.Data.ID == "" || payload.Data.Status != "ready" {
					t.Fatal("合法配图未通过隔离审核", payload.Data)
				}
				data, err := service.ReadImage(ctx, author, "", payload.Data.ID, "original", "", "")
				must(err)
				if len(data) == 0 || http.DetectContentType(data) != "image/jpeg" {
					t.Fatal("合法配图原图不可读")
				}
			} else if !strings.Contains(res.Body.String(), sample.errorCode) {
				t.Fatal("缺少预期的配图错误码", sample.errorCode, res.Body)
			}
		}
		req := httptest.NewRequest(http.MethodPost, unrelated, bytes.NewReader(make([]byte, (1<<20)+1)))
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != http.StatusRequestEntityTooLarge {
			t.Fatal("普通路由限额被放宽", res.Code)
		}
	})
	t.Run("图片回调按当前预约持久化，失败重试不产生新图片", func(t *testing.T) {
		var traces []string
		asynchronous, err := guide.New(db, zap.NewNop(), serviceConfig, bytes.Repeat([]byte{62}, 32), lookup,
			nil, func(ctx context.Context, owner, reservation string, _ int, _ []byte) error {
				ids := strings.Split(reservation, ":")
				trace := uuid.NewString()
				traces = append(traces, trace)
				if err := guide.BindImageReview(ctx, db, owner, ids[1], ids[2], trace); err != nil {
					return err
				}
				return command.ErrMediaReviewPending
			}, nil, false)
		must(err)
		image, err := asynchronous.UploadImage(ctx, author, uuid.NewString(), "", "image/png", raw.Bytes())
		must(err)
		if image.Status != "scanning" || len(traces) != 1 {
			t.Fatal("未创建一个持久关联的扫描", image.Status, len(traces))
		}
		_, err = asynchronous.OwnImage(ctx, author, "", image.ID)
		must(err)
		if len(traces) != 1 {
			t.Fatal("读取待审图重复预约")
		}
		owned, err := guide.RecordImageReview(ctx, db, traces[0], "failed")
		must(err)
		if !owned {
			t.Fatal("无缓存时未识别回调归属")
		}
		retry, err := asynchronous.RetryImage(ctx, author, "", image.ID)
		must(err)
		if retry.ID != image.ID || len(traces) != 2 {
			t.Fatal("重试更换资源或未提交新预约", retry.ID, len(traces))
		}
		owned, err = guide.RecordImageReview(ctx, db, traces[0], "risky")
		must(err)
		if owned {
			t.Fatal("旧回调仍与当前预约关联")
		}
		_, err = guide.RecordImageReview(ctx, db, traces[1], "pass")
		must(err)
		_, err = guide.RecordImageReview(ctx, db, traces[1], "risky")
		must(err)
		result, err := asynchronous.OwnImage(ctx, author, "", image.ID)
		must(err)
		if result.Status != "ready" {
			t.Fatal("重复回调覆盖审核终态", result.Status)
		}
	})
	first := guide.DraftInput{Title: "首次公开标题", Body: "首次公开正文\n![蓝色图书馆](guide-image:" + a + ")", Category: "life", ImageIDs: []string{a, b}}
	saved, err := service.SaveDraft(ctx, author, uuid.NewString(), "", "", first)
	must(err)
	_, err = service.OwnDraft(ctx, other, "", saved.ID)
	expect(err, command.ErrNotFound)
	submit := func(draft guide.Draft) guide.Draft {
		t.Helper()
		result, err := service.ApplyDraftAction(ctx, author, uuid.NewString(), "", draft.ID, "", "submit", guide.VersionInput{ExpectedVersion: draft.Version})
		must(err)
		return result
	}
	approve := func(draft guide.Draft) {
		t.Helper()
		_, err := service.DecideReview(ctx, reviewer, uuid.NewString(), "", *draft.AttemptID, guide.ReviewDecision{Decision: "approve", ExpectedVersion: 1})
		must(err)
	}
	firstKey := uuid.NewString()
	published, err := service.ApplyDraftAction(ctx, author, firstKey, "", saved.ID, "", "submit", guide.VersionInput{ExpectedVersion: saved.Version})
	must(err)
	_, err = service.PublicGuide(ctx, "", "", saved.ID)
	expect(err, command.ErrNotFound)
	router := httpapi.New(zap.NewNop(), nil)
	httpapi.RegisterGuides(router, service)
	get := func(path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		return response
	}
	write := func(method, path, token, key string, input any) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(input)
		must(err)
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Idempotency-Key", key)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		return response
	}
	assertError := func(response *httptest.ResponseRecorder, status int, code string, block, position *int) {
		t.Helper()
		if response.Code != status {
			t.Fatalf("返回 %d，应为 %d：%s", response.Code, status, response.Body)
		}
		var descriptor command.LocatedRejection
		must(json.Unmarshal(response.Body.Bytes(), &descriptor))
		if descriptor.Code != code || !sameGuidePosition(descriptor.BlockIndex, block) ||
			!sameGuidePosition(descriptor.ImagePosition, position) {
			t.Fatalf("阻断反馈错误：%s", response.Body)
		}
	}
	t.Run("保存重放保留原保存代次，当前稿及图片顺序独立变化", func(t *testing.T) {
		decodeSave := func(response *httptest.ResponseRecorder, status int, savedVersion, currentVersion int64) guide.Draft {
			t.Helper()
			if response.Code != status {
				t.Fatalf("保存回执为 %d：%s", response.Code, response.Body)
			}
			var envelope struct{ Data guide.Draft }
			must(json.Unmarshal(response.Body.Bytes(), &envelope))
			out := envelope.Data
			if out.ID == "" || out.Body == nil || out.BodyBlocks != nil || out.Excerpt != nil || out.SubmitBlockers == nil ||
				out.SavedVersion != savedVersion || out.Version != currentVersion {
				t.Fatalf("保存回执字段错误：%s", response.Body)
			}
			return out
		}
		createKey := uuid.NewString()
		base := guide.DraftInput{Title: "\u3000示例标题\uFEFF", Body: "  入口\r\n![站点](guide-image:" + a + ")\r", Category: "life", ImageIDs: []string{a, b}}
		created := decodeSave(write(http.MethodPost, "/api/v1/me/guides", author, createKey, base), http.StatusCreated, 1, 1)
		if created.Title != "示例标题" || *created.Body != "  入口\n![站点](guide-image:"+a+")\n" {
			t.Fatal("创建回执未保留规范正文", created)
		}
		path := "/api/v1/me/guides/" + created.ID
		original := guide.DraftInput{Title: created.Title, Category: "life", Body: *created.Body, ImageIDs: []string{a, b}, ExpectedVersion: 1}
		key := uuid.NewString()
		decodeSave(write(http.MethodPut, path+"/draft", author, key, original), http.StatusOK, 2, 2)
		newer := original
		newer.ExpectedVersion, newer.ImageIDs = 2, []string{b, a}
		decodeSave(write(http.MethodPut, path+"/draft", author, uuid.NewString(), newer), http.StatusOK, 3, 3)
		replay := decodeSave(write(http.MethodPut, path+"/draft", author, key, original), http.StatusOK, 2, 3)
		if !slices.Equal(replay.ImageIDs, []string{b, a}) || *replay.Body != original.Body {
			t.Fatal("核实回执没有准确返回当前稿", replay)
		}
		firstReplay := decodeSave(write(http.MethodPost, "/api/v1/me/guides", author, createKey, base), http.StatusCreated, 1, 3)
		var createdCount int64
		must(db.Model(&entity.CommunityGuide{}).Where("owner_id=? AND title=?", students[author], created.Title).Count(&createdCount).Error)
		if firstReplay.ID != created.ID || createdCount != 1 {
			t.Fatalf("首存核实创建了额外稿件：%s, %d", firstReplay.ID, createdCount)
		}
		assertError(write(http.MethodPut, path+"/draft", author, key, newer), http.StatusConflict, "IDEMPOTENCY_CONFLICT", nil, nil)
		assertError(write(http.MethodPost, path+"/submissions", author, uuid.NewString(), guide.VersionInput{ExpectedVersion: 2}),
			http.StatusConflict, "VERSION_CONFLICT", nil, nil)
		var attempts int64
		must(db.Model(&entity.CommunityGuideAttempt{}).Where("guide_id=?", created.ID).Count(&attempts).Error)
		if attempts != 0 {
			t.Fatal("冲突请求创建了审核尝试", attempts)
		}
		deletion := write(http.MethodDelete, path, author, uuid.NewString(), guide.VersionInput{ExpectedVersion: 3})
		var envelope struct{ Data map[string]json.RawMessage }
		must(json.Unmarshal(deletion.Body.Bytes(), &envelope))
		if deletion.Code != http.StatusOK || len(envelope.Data) != 3 || string(envelope.Data["status"]) != `"deleted"` {
			t.Fatalf("删除回执携带多余字段：%s", deletion.Body)
		}
		assertError(write(http.MethodPost, "/api/v1/me/guides", author, createKey, base), http.StatusNotFound, "NOT_FOUND", nil, nil)
	})
	t.Run("已处理的原审核命令独立于另一窗口后续稿件", func(t *testing.T) {
		otherWindow := uuid.NewString()
		ownerID := students[author]
		hash := sha256.Sum256([]byte(otherWindow))
		must(db.Create(&entity.Session{
			ID: uuid.NewString(), AccountID: &ownerID, TokenHash: hash[:], AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour),
		}).Error)
		students[otherWindow] = ownerID
		for _, outcome := range []struct {
			state, decision, editedBody string
			editedImages                []string
		}{
			{"withdrawn", "", "新正文", []string{a, b}},
			{"rejected", "reject", "**甲****乙**\n![新图注](guide-image:" + a + ")", []string{a, b}},
			{"approved", "approve", "**甲****乙**\n![入口](guide-image:" + a + ")", []string{b, a}},
		} {
			t.Run(outcome.state, func(t *testing.T) {
				input := guide.DraftInput{
					Title: "双窗口样稿 " + outcome.state, Category: "life",
					Body: "**甲****乙**\n![入口](guide-image:" + a + ")", ImageIDs: []string{a, b},
				}
				created := readGuideHTTPData[guide.Draft](t, write(http.MethodPost, "/api/v1/me/guides", author, uuid.NewString(), input), http.StatusCreated)
				path := "/api/v1/me/guides/" + created.ID
				t.Cleanup(func() {
					current := readGuideHTTPData[guide.Draft](t, get(path, author), http.StatusOK)
					readGuideHTTPData[guide.Draft](t, write(http.MethodDelete, path, author, uuid.NewString(),
						guide.VersionInput{ExpectedVersion: current.Version}), http.StatusOK)
				})
				submitKey, terminalKey := uuid.NewString(), uuid.NewString()
				submissionInput := guide.VersionInput{ExpectedVersion: created.Version}
				pending := readGuideHTTPData[guide.Draft](t, write(http.MethodPost, path+"/submissions", author, submitKey, submissionInput), http.StatusOK)
				if pending.CommandAttempt == nil || pending.CommandAttempt.ID == "" || pending.CommandAttempt.Status != "pending" {
					t.Fatalf("原提交未进入人工队列：%+v", pending)
				}
				attemptID := pending.CommandAttempt.ID
				decisionPath := "/api/v1/admin/guide-reviews/" + attemptID + "/decision"
				const reason = "请核对入口说明"
				decisionInput := guide.ReviewDecision{Decision: outcome.decision, ExpectedVersion: 1}
				if outcome.decision == "reject" {
					decisionInput.Reason = "\u0085\u2002" + reason + "\u0085\n"
				}
				withdrawPath := path + "/submissions/" + attemptID + "/withdraw"
				withdrawInput := guide.VersionInput{ExpectedVersion: pending.Version}
				if outcome.state == "withdrawn" {
					readGuideHTTPData[guide.Draft](t, write(http.MethodPost, withdrawPath, otherWindow, terminalKey, withdrawInput), http.StatusOK)
				} else {
					readGuideHTTPData[guide.ReviewDetail](t, write(http.MethodPost, decisionPath, reviewer, terminalKey, decisionInput), http.StatusOK)
				}
				input.ExpectedVersion, input.Body, input.ImageIDs = pending.Version+1, outcome.editedBody, outcome.editedImages
				latest := readGuideHTTPData[guide.Draft](t, write(http.MethodPut, path+"/draft", otherWindow, uuid.NewString(), input), http.StatusOK)
				replay := readGuideHTTPData[guide.Draft](t, write(http.MethodPost, path+"/submissions", author, submitKey, submissionInput), http.StatusOK)
				if replay.ID != created.ID || replay.CommandAttempt == nil || replay.CommandAttempt.ID != attemptID ||
					replay.CommandAttempt.Status != outcome.state || replay.Version != latest.Version || replay.Body == nil ||
					*replay.Body != input.Body || !slices.Equal(replay.ImageIDs, input.ImageIDs) ||
					(outcome.state == "approved" && replay.Status != "draft") {
					t.Fatalf("原尝试回执与当前稿件混淆：%+v", replay)
				}
				stale := input
				stale.ExpectedVersion, stale.Body = pending.Version, "旧窗口试图覆盖"
				assertError(write(http.MethodPut, path+"/draft", author, uuid.NewString(), stale), http.StatusConflict, "VERSION_CONFLICT", nil, nil)
				var attempts int64
				must(db.Model(&entity.CommunityGuideAttempt{}).Where("guide_id=?", created.ID).Count(&attempts).Error)
				if attempts != 1 {
					t.Fatalf("原命令核实增加了审核尝试：%d", attempts)
				}
				if outcome.state == "withdrawn" {
					withdrawn := readGuideHTTPData[guide.Draft](t, write(http.MethodPost, withdrawPath, otherWindow, terminalKey, withdrawInput), http.StatusOK)
					if withdrawn.CommandAttempt == nil || *withdrawn.CommandAttempt != *replay.CommandAttempt || withdrawn.Version != latest.Version {
						t.Fatalf("撤回原键核实错误：%+v", withdrawn)
					}
					return
				}

				// 获批版换版后，原管理员决定仍以原尝试和原快照为准。
				var newPublic string
				if outcome.state == "approved" {
					next := readGuideHTTPData[guide.Draft](t, write(http.MethodPost, path+"/submissions", otherWindow,
						uuid.NewString(), guide.VersionInput{ExpectedVersion: latest.Version}), http.StatusOK)
					if next.CommandAttempt == nil || next.CommandAttempt.ID == attemptID {
						t.Fatalf("新稿件没有建立独立尝试：%+v", next)
					}
					newPublic = next.CommandAttempt.ID
					readGuideHTTPData[guide.ReviewDetail](t, write(http.MethodPost, "/api/v1/admin/guide-reviews/"+newPublic+"/decision",
						reviewer, uuid.NewString(), decisionInput), http.StatusOK)
				}
				review := readGuideHTTPData[guide.ReviewDetail](t, write(http.MethodPost, decisionPath, reviewer, terminalKey, decisionInput), http.StatusOK)
				if review.ID != attemptID || review.Version != 2 || review.Status != outcome.state || review.Submission.AttemptID != attemptID ||
					(outcome.state == "rejected" && review.RejectionReason != reason) ||
					(newPublic != "" && (review.Public == nil || review.Public.AttemptID != newPublic)) {
					t.Fatalf("原审核决定回执错误：%+v", review)
				}
				var audits []entity.CommunityGuideAction
				must(db.Where("operation=? AND target_id=?", "review", attemptID).Find(&audits).Error)
				if len(audits) != 1 || (outcome.state == "rejected" && audits[0].Reason != reason) {
					t.Fatalf("重放导致多次审计或理由不一致：%+v", audits)
				}
			})
		}
	})
	t.Run("正文和图片错误返回原位置并对外统一处理不可用资源", func(t *testing.T) {
		path := "/api/v1/me/guides"
		body := "![外图](https://example.invalid/image)"
		assertError(write(http.MethodPost, path, author, uuid.NewString(), guide.DraftInput{
			Title: "样例标题", Category: "life", Body: body, ImageIDs: []string{},
		}), http.StatusBadRequest, "GUIDE_IMAGE_TARGET_INVALID", new(0), nil)
		unknown := uuid.NewString()
		for _, imageID := range []string{unknown, a} {
			assertError(write(http.MethodPost, path, other, uuid.NewString(), guide.DraftInput{
				Title: "样例标题", Category: "life", Body: "出发\n![图片](guide-image:" + imageID + ")", ImageIDs: []string{imageID},
			}), http.StatusConflict, "GUIDE_IMAGE_INVALID", new(1), new(0))
		}
		assertError(write(http.MethodPost, path, author, uuid.NewString(), guide.DraftInput{
			Title: "样例标题", Category: "life", Body: "![图片](guide-image:" + a + ")", ImageIDs: []string{},
		}), http.StatusConflict, "GUIDE_IMAGE_INVALID", new(0), nil)
		assertError(write(http.MethodPost, path, author, uuid.NewString(), guide.DraftInput{
			Title: "样例标题", Category: "life", Body: "![第一处](guide-image:" + a + ")\n![" + strings.Repeat("图", 121) + "](guide-image:" + a + ")",
			ImageIDs: []string{a},
		}), http.StatusUnprocessableEntity, "GUIDE_CAPTION_LIMIT", new(1), new(0))
		row, err := service.SaveDraft(ctx, author, uuid.NewString(), "", "", guide.DraftInput{
			Title: "样例标题", Category: "life", Body: "![只有图注](guide-image:" + a + ")", ImageIDs: []string{a},
		})
		must(err)
		if row.CanSubmit || len(row.SubmitBlockers) != 1 || row.SubmitBlockers[0].Code != "GUIDE_BODY_REQUIRED" {
			t.Fatal("只有图注可暂存但不可送审", row)
		}
		assertError(write(http.MethodPost, path+"/"+row.ID+"/submissions", author, uuid.NewString(), guide.VersionInput{ExpectedVersion: 1}),
			http.StatusUnprocessableEntity, "GUIDE_BODY_REQUIRED", nil, nil)
	})
	authorPath := "/api/v1/me/guides/" + saved.ID
	readAuthor := func(t *testing.T) guide.Draft {
		t.Helper()
		response := get(authorPath, author)
		if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("作者详情状态为 %d", response.Code)
		}
		var envelope struct {
			Data guide.Draft `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		return envelope.Data
	}
	assertSnapshot := func(t *testing.T, snapshot *guide.ReviewSnapshot, input guide.DraftInput, revision int64) {
		t.Helper()
		if snapshot == nil || snapshot.Revision != revision || snapshot.Title != input.Title ||
			snapshot.Body == nil || *snapshot.Body != input.Body || snapshot.Category != input.Category ||
			snapshot.AttemptID != "" || !slices.Equal(snapshot.ImageIDs, input.ImageIDs) || len(snapshot.Images) != len(input.ImageIDs) {
			t.Fatalf("作者快照不符：%+v", snapshot)
		}
		for i, img := range snapshot.Images {
			id := input.ImageIDs[i]
			root := "/api/v1/guide-images/" + id + "/"
			if img.ID != id || img.ThumbnailURL != root+"thumbnail" ||
				img.PreviewURL != root+"preview" || img.OriginalURL != root+"original" {
				t.Fatalf("作者快照图片顺序或权限范围不符：%+v", img)
			}
		}
	}
	t.Run("首次送审仅本人可读取送审快照", func(t *testing.T) {
		detail := readAuthor(t)
		assertSnapshot(t, detail.SubmissionSnapshot, first, published.Version)
		if detail.PublicSnapshot != nil || detail.PublicVisible != nil || published.SubmissionSnapshot != nil {
			t.Fatal("首次送审返回了公开版或写入回执带有快照")
		}
		for token, wantStatus := range map[string]int{other: http.StatusNotFound, "": http.StatusUnauthorized} {
			response := get(authorPath, token)
			if response.Code != wantStatus || strings.Contains(response.Body.String(), first.Body) {
				t.Fatalf("未授权作者详情状态为 %d，应为 %d", response.Code, wantStatus)
			}
		}
	})
	settings, err := publishingpolicy.New(db, zap.NewNop(), serviceConfig)
	must(err)
	policy, err := settings.Public(ctx, "")
	must(err)
	off, on := false, true
	change, err := settings.Save(ctx, admin, uuid.NewString(), "", publishingpolicy.SaveInput{
		ExpectedVersion: policy.Version, WhisperRequiresVerification: &off, WishRequiresVerification: &off,
		CommentRequiresVerification: &off, GuideRequiresVerification: &on,
	})
	must(err)
	approve(published)
	change, err = settings.Save(ctx, admin, uuid.NewString(), "", publishingpolicy.SaveInput{
		ExpectedVersion: change.Version, WhisperRequiresVerification: &off, WishRequiresVerification: &off, CommentRequiresVerification: &off,
	})
	must(err)
	if !change.GuideRequiresVerification {
		t.Fatal("旧策略写丢失攻略开关")
	}
	current, err := service.OwnDraft(ctx, author, "", saved.ID)
	must(err)
	second := guide.DraftInput{Title: "改稿标题", Body: "1. 改稿正文\n![橙色亭子](guide-image:" + c + ")", Category: "other", ImageIDs: []string{a, c}, ExpectedVersion: current.Version}
	revision, err := service.SaveDraft(ctx, author, uuid.NewString(), "", saved.ID, second)
	must(err)
	_, err = service.ApplyDraftAction(ctx, author, uuid.NewString(), "", revision.ID, "", "submit", guide.VersionInput{ExpectedVersion: revision.Version})
	expect(err, command.ErrVerificationRequired)
	_, err = settings.Save(ctx, admin, uuid.NewString(), "", publishingpolicy.SaveInput{
		ExpectedVersion: change.Version, WhisperRequiresVerification: &off, WishRequiresVerification: &off,
		CommentRequiresVerification: &off, GuideRequiresVerification: &off,
	})
	must(err)
	pending := submit(revision)
	firstReplay, err := service.ApplyDraftAction(ctx, author, firstKey, "", saved.ID, "", "submit", guide.VersionInput{ExpectedVersion: saved.Version})
	must(err)
	if firstReplay.Status != "pending" || *firstReplay.AttemptID != *pending.AttemptID ||
		firstReplay.CommandAttempt == nil || firstReplay.CommandAttempt.ID != *published.AttemptID || firstReplay.CommandAttempt.Status != "approved" {
		t.Fatal("原送审回执覆盖了当前改稿尝试", firstReplay)
	}
	paused, err := guide.New(db, zap.NewNop(), serviceConfig, bytes.Repeat([]byte{62}, 32), lookup, nil, nil, nil, true)
	must(err)
	_, err = paused.ApplyDraftAction(ctx, author, uuid.NewString(), "", saved.ID, "", "submit", guide.VersionInput{ExpectedVersion: pending.Version})
	expect(err, command.ErrReviewPending)
	_, err = paused.ApplyDraftAction(ctx, author, firstKey, "", saved.ID, "", "submit", guide.VersionInput{ExpectedVersion: saved.Version})
	must(err)
	_, err = paused.PublicGuide(ctx, "", "", saved.ID)
	must(err)
	assertImages := func(id string, shouldRead bool) {
		t.Helper()
		for _, variant := range []string{"thumbnail", "preview", "original"} {
			data, err := service.ReadImage(ctx, "", "", id, variant, saved.ID, "")
			if shouldRead {
				must(err)
				if len(data) == 0 {
					t.Fatal("公开图为空", variant)
				}
			} else {
				expect(err, command.ErrNotFound)
			}
		}
	}
	card, err := service.PublicGuide(ctx, "", "", saved.ID)
	must(err)
	if card.Title != first.Title || (card.RevisionPending == nil || *card.RevisionPending) || !card.AuthorUnverified {
		t.Fatal("待审期间未保持旧公开版本", card)
	}
	privateReader, err := service.PublicGuide(command.WithCommentExperience(ctx), "", "", saved.ID)
	must(err)
	if privateReader.RevisionPending != nil || privateReader.Title != first.Title {
		t.Fatal("新版攻略公共详情泄露新稿状态")
	}
	assertImages(a, true)
	assertImages(b, true)
	assertImages(c, false)
	t.Run("待审改稿使用冻结快照且图片只授权作者", func(t *testing.T) {
		// 模拟编辑稿与送审时内容不一致，防止作者详情误从编辑稿拼装送审快照。
		working := db.Model(&entity.CommunityGuide{}).Where("id=?", saved.ID)
		if err := working.UpdateColumn("title", "当前工作稿标题").Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := working.UpdateColumn("title", second.Title).Error; err != nil {
				t.Error(err)
			}
		})
		detail := readAuthor(t)
		assertSnapshot(t, detail.PublicSnapshot, first, published.Version)
		assertSnapshot(t, detail.SubmissionSnapshot, second, pending.Version)
		if detail.Title != "当前工作稿标题" || detail.PublicVisible == nil || !*detail.PublicVisible {
			t.Fatalf("公开状态或工作稿不符：%+v", detail)
		}
		preview := detail.SubmissionSnapshot.Images[1].PreviewURL
		for token, wantStatus := range map[string]int{author: http.StatusOK, other: http.StatusNotFound, "": http.StatusUnauthorized} {
			response := get(preview, token)
			if response.Code != wantStatus {
				t.Fatalf("送审图片返回状态 %d，应为 %d", response.Code, wantStatus)
			}
			if wantStatus == http.StatusOK && (!strings.HasPrefix(response.Header().Get("Content-Type"), "image/") || response.Body.Len() == 0) {
				t.Fatal("作者收到空图片")
			}
		}
		list := get("/api/v1/me/guides", author)
		if list.Code != http.StatusOK || strings.Contains(list.Body.String(), "_snapshot") {
			t.Fatalf("攻略列表应省略快照，收到状态 %d", list.Code)
		}
	})
	t.Run("治理岗可读下架攻略的当前已审图文", func(t *testing.T) {
		detail, err := service.ReadGovernance(ctx, moderator, saved.ID)
		must(err)
		if detail.Title != first.Title || len(detail.BodyBlocks) != 2 || detail.BodyBlocks[1].ImageID != a || detail.Category != first.Category ||
			len(detail.Images) != 2 || detail.Images[0].ID != a || detail.Images[1].ID != b ||
			!strings.Contains(detail.Images[1].PreviewURL, "/admin/guide-governance/"+saved.ID+"/images/") {
			t.Fatalf("治理详情没有返回当前已审版：%+v", detail)
		}
		_, err = service.ReadGovernance(ctx, reviewer, saved.ID)
		expect(err, command.ErrForbidden)
		_, err = service.ReadGovernanceImage(ctx, reviewer, saved.ID, a, "preview")
		expect(err, command.ErrForbidden)
		_, err = service.ReadImage(ctx, moderator, "", c, "original", "", *pending.AttemptID)
		expect(err, command.ErrForbidden)
		_, err = service.ReadGovernanceImage(ctx, moderator, saved.ID, c, "original")
		expect(err, command.ErrNotFound)
		publicRevision := detail.PublicRevision
		hide := true
		hidden, err := service.SetVisibility(ctx, moderator, uuid.NewString(), "", saved.ID, guide.VisibilityInput{
			Hidden: &hide, Reason: "临时下架核实", ExpectedVersion: detail.Version,
		})
		must(err)
		assertImages(b, false)
		ownerDetail := readAuthor(t)
		assertSnapshot(t, ownerDetail.PublicSnapshot, first, published.Version)
		assertSnapshot(t, ownerDetail.SubmissionSnapshot, second, pending.Version)
		if ownerDetail.PublicVisible == nil || *ownerDetail.PublicVisible ||
			get(ownerDetail.PublicSnapshot.Images[1].PreviewURL, author).Code != http.StatusOK {
			t.Fatal("下架后旧版应标记为不可见并保留作者私有读图")
		}
		_, err = service.PublicGuide(ctx, "", "", saved.ID)
		expect(err, command.ErrNotFound)
		detail, err = service.ReadGovernance(ctx, moderator, saved.ID)
		must(err)
		if !detail.Hidden || detail.PublicRevision != publicRevision {
			t.Fatal("治理岗无法核对下架后的已审版", detail)
		}
		for _, variant := range []string{"preview", "original"} {
			data, err := service.ReadGovernanceImage(ctx, moderator, saved.ID, b, variant)
			must(err)
			if len(data) == 0 {
				t.Fatal("治理读图为空", variant)
			}
		}
		router := gin.New()
		httpapi.RegisterGuides(router, service)
		req := httptest.NewRequest(http.MethodGet, detail.Images[1].PreviewURL, nil)
		req.Header.Set("Authorization", "Bearer "+moderator)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
			!strings.HasPrefix(response.Header().Get("Content-Type"), "image/") {
			t.Fatalf("下架图片应按治理权限返回受控图片，收到状态 %d", response.Code)
		}
		hide = false
		_, err = service.SetVisibility(ctx, moderator, uuid.NewString(), "", saved.ID, guide.VisibilityInput{
			Hidden: &hide, Reason: "恢复公开", ExpectedVersion: hidden.Version,
		})
		must(err)
		pending, err = service.OwnDraft(ctx, author, "", saved.ID)
		must(err)
	})
	t.Run("审核两栏按各自尝试取图，公开封面失效不补位", func(t *testing.T) {
		detail, err := service.AdminReview(ctx, reviewer, *pending.AttemptID)
		must(err)
		if detail.Submission.AttemptID != detail.ID || detail.Submission.Body != nil || detail.Public == nil ||
			detail.Public.AttemptID != *published.AttemptID || detail.Public.Body != nil ||
			!slices.Equal(detail.Submission.ImageIDs, []string{a, c}) || !slices.Equal(detail.Public.ImageIDs, []string{a, b}) {
			t.Fatalf("两栏未投影各自合法快照：%+v", detail)
		}
		for _, view := range []guide.ReviewSnapshot{detail.Submission, *detail.Public} {
			for _, image := range view.Images {
				if !strings.HasSuffix(image.PreviewURL, "?attempt_id="+view.AttemptID) || get(image.PreviewURL, reviewer).Code != http.StatusOK {
					t.Fatalf("本栏图片取图失败：%+v", image)
				}
			}
		}
		for _, path := range []string{
			strings.Replace(detail.Submission.Images[1].PreviewURL, detail.ID, detail.Public.AttemptID, 1),
			strings.Replace(detail.Public.Images[1].PreviewURL, detail.Public.AttemptID, detail.ID, 1),
			detail.Submission.Images[0].PreviewURL + "&extra=x",
			strings.Replace(detail.Submission.Images[0].PreviewURL, "attempt_id", "attempt%5fid", 1),
			strings.Replace(detail.Submission.Images[0].PreviewURL, "/preview", "/pre%76iew", 1),
		} {
			if res := get(path, reviewer); res.Code != http.StatusNotFound {
				t.Fatalf("错误作用域取图返回 %d：%s", res.Code, res.Body)
			}
		}
		imageRow := db.Model(&entity.CommunityGuideImage{}).Where("id=?", a)
		must(imageRow.Update("status", "failed").Error)
		t.Cleanup(func() { must(imageRow.Update("status", "ready").Error) })
		for _, path := range []string{"/api/v1/guides", "/api/v1/guides/" + saved.ID} {
			res := get(path, "")
			if res.Code != http.StatusOK || strings.Contains(res.Body.String(), `"cover"`) {
				t.Fatalf("原封面失效后被补位：%s", res.Body)
			}
		}
		governance, err := service.ReadGovernance(ctx, moderator, saved.ID)
		must(err)
		if !slices.Equal(governance.ImageIDs, []string{a, b}) || len(governance.Images) != 1 || governance.Images[0].Position != 1 {
			t.Fatalf("治理详情未保留缺图位置：%+v", governance)
		}
		_, err = service.DecideReview(ctx, reviewer, uuid.NewString(), "", detail.ID, guide.ReviewDecision{
			Decision: "approve", ExpectedVersion: detail.Version,
		})
		var missing *command.LocatedRejection
		if !errors.As(err, &missing) || missing.Code != "GUIDE_IMAGE_FAILED" || missing.BlockIndex != nil ||
			!sameGuidePosition(missing.ImagePosition, new(0)) {
			t.Fatalf("批准未复核文末图状态：%v", err)
		}
	})
	privileged, err := service.ReadImage(ctx, reviewer, "", c, "original", "", *pending.AttemptID)
	must(err)
	if len(privileged) == 0 {
		t.Fatal("审核员读不到正在审核的图片")
	}
	_, err = service.ReadImage(ctx, other, "", c, "original", "", "")
	expect(err, command.ErrNotFound)
	withdrawn, err := service.ApplyDraftAction(ctx, author, uuid.NewString(), "", saved.ID, *pending.AttemptID,
		"withdraw", guide.VersionInput{ExpectedVersion: pending.Version})
	must(err)
	if withdrawn.Status != "withdrawn" || len(withdrawn.Images) != 2 {
		t.Fatal("撤回未保留草稿", withdrawn)
	}
	if detail := readAuthor(t); detail.SubmissionSnapshot != nil || detail.PublicSnapshot != nil || detail.PublicVisible != nil {
		t.Fatal("撤回后作者详情仍返回待审快照")
	}
	rejectedAttempt := submit(withdrawn)
	_, err = service.DecideReview(ctx, reviewer, uuid.NewString(), "", *rejectedAttempt.AttemptID, guide.ReviewDecision{
		Decision: "reject", Reason: "请核对路线名称", ExpectedVersion: 1,
	})
	must(err)
	rejected, err := service.OwnDraft(ctx, author, "", saved.ID)
	must(err)
	if rejected.RejectionReason != "请核对路线名称" || rejected.Status != "rejected" {
		t.Fatal("驳回理由不可回读", rejected)
	}
	retry := submit(rejected)
	t.Run("原送审重放与人工通过并发仍返回一致状态", func(t *testing.T) {
		withdraw, err := service.ApplyDraftAction(ctx, author, uuid.NewString(), "", saved.ID, *retry.AttemptID,
			"withdraw", guide.VersionInput{ExpectedVersion: retry.Version})
		must(err)
		key := uuid.NewString()
		input := guide.VersionInput{ExpectedVersion: withdraw.Version}
		attempt, err := service.ApplyDraftAction(ctx, author, key, "", saved.ID, "", "submit", input)
		must(err)
		decisionKey := uuid.NewString()
		decision := guide.ReviewDecision{Decision: "approve", ExpectedVersion: 1}
		start := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			<-start
			_, err := service.DecideReview(ctx, reviewer, decisionKey, "", *attempt.AttemptID, decision)
			done <- err
		}()
		close(start)
		for range 5 {
			replay, err := service.ApplyDraftAction(ctx, author, key, "", saved.ID, "", "submit", input)
			must(err)
			if replay.CommandAttempt == nil || replay.CommandAttempt.ID != *attempt.AttemptID ||
				(replay.Status == "pending") != (replay.CommandAttempt.Status == "pending") ||
				(replay.Status == "published") != (replay.CommandAttempt.Status == "approved") {
				t.Fatalf("原尝试混合了审批前后版本：%+v", replay)
			}
		}
		must(<-done)
		out, err := service.DecideReview(ctx, reviewer, decisionKey, "", *attempt.AttemptID, decision)
		must(err)
		if out.ID != *attempt.AttemptID || out.Version != 2 || out.Status != "approved" || out.Automatic || out.Submission.AttemptID != out.ID {
			t.Fatalf("人工审核回执未保留原决定：%+v", out)
		}
		var count int64
		must(db.Model(&entity.CommunityGuideAction{}).Where("operation=? AND target_id=?", "review", out.ID).Count(&count).Error)
		if count != 1 {
			t.Fatal("原决定重放重复写入审计", count)
		}
	})
	card, err = service.PublicGuide(ctx, "", "", saved.ID)
	must(err)
	if card.Title != second.Title || card.Category != "other" || (card.RevisionPending == nil || *card.RevisionPending) || card.Images == nil || len(*card.Images) != 2 {
		t.Fatal("未切换到已审核新稿", card)
	}
	assertImages(a, true)
	assertImages(b, false)
	assertImages(c, true)
	_, err = service.ReadGovernanceImage(ctx, moderator, saved.ID, b, "preview")
	expect(err, command.ErrNotFound)
	last, err := service.OwnDraft(ctx, author, "", saved.ID)
	must(err)
	latestAttempt := submit(last)
	_, err = service.ApplyDraftAction(ctx, author, uuid.NewString(), "", saved.ID, "", "delete", guide.VersionInput{ExpectedVersion: latestAttempt.Version})
	must(err)
	_, err = service.PublicGuide(ctx, "", "", saved.ID)
	expect(err, command.ErrNotFound)
	_, err = service.DecideReview(ctx, reviewer, uuid.NewString(), "", *latestAttempt.AttemptID, guide.ReviewDecision{Decision: "approve", ExpectedVersion: 1})
	if !slices.ContainsFunc([]error{command.ErrNotFound, command.ErrVersionConflict}, func(target error) bool { return errors.Is(err, target) }) {
		t.Fatal("迟到审核仍可写入已删除稿件", err)
	}
	assertImages(c, false)
	_, err = service.ReadGovernance(ctx, moderator, saved.ID)
	expect(err, command.ErrNotFound)

	t.Run("有效词库与媒体检测均通过时在送审事务内直接发布", func(t *testing.T) {
		for _, kind := range []string{"crisis", "school", "ordinary_violation"} {
			id := uuid.NewString()
			must(db.Create(&entity.WordlistVersion{ID: id, Type: kind, Version: 2, Status: "published"}).Error)
			must(db.Model(&entity.WordlistHead{}).Where("kind=?", kind).
				Updates(map[string]any{"version": 3, "effective_id": id}).Error)
			if kind == "ordinary_violation" {
				must(db.Create(&entity.WordlistEntry{
					ID: uuid.NewString(), VersionID: id, Entry: "样例复核标记", MatchMode: "contains", Action: "hint",
				}).Error)
			}
		}
		must(moderation.InitializeBuiltin(ctx, db))
		wordlists := new(moderation.ActivityTextChecker)
		textCheck := func(_ context.Context, _ *gorm.DB, _ string, _ int, fields []string) error {
			if strings.Contains(strings.Join(fields, "\n"), "微信需要复核的验收标记") {
				return command.ErrContentReview
			}
			if slices.Contains(fields, "微信明确拒绝的验收标记") {
				return command.ErrContentViolation
			}
			if slices.Contains(fields, "微信检测不可用验收标记") {
				return command.ErrUnavailable
			}
			return nil
		}
		auto, err := guide.New(db, zap.NewNop(), serviceConfig, bytes.Repeat([]byte{62}, 32), lookup,
			textCheck, func(context.Context, string, string, int, []byte) error { return nil },
			wordlists.ScanReview, false)
		must(err)
		save := func(client *guide.Service, id string, version int64, title, body string, images ...string) guide.Draft {
			t.Helper()
			out, err := client.SaveDraft(ctx, author, uuid.NewString(), "", id, guide.DraftInput{
				Title: title, Body: body, Category: "life", ImageIDs: append([]string{}, images...), ExpectedVersion: version,
			})
			must(err)
			return out
		}
		submit := func(client *guide.Service, row guide.Draft, key string) (guide.Draft, error) {
			t.Helper()
			return client.ApplyDraftAction(ctx, author, key, "", row.ID, "", "submit", guide.VersionInput{
				ExpectedVersion: row.Version,
			})
		}
		clean := save(auto, "", 0, "校园绿道路线", "沿图书馆外侧慢行", a, b)
		key := uuid.NewString()
		router := httpapi.New(zap.NewNop(), nil)
		httpapi.RegisterGuides(router, auto)
		input, err := json.Marshal(guide.VersionInput{ExpectedVersion: clean.Version})
		must(err)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/me/guides/"+clean.ID+"/submissions", bytes.NewReader(input))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+author)
		req.Header.Set("Idempotency-Key", key)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		var wire struct {
			Data guide.Draft `json:"data"`
		}
		must(json.Unmarshal(res.Body.Bytes(), &wire))
		first := wire.Data
		if res.Code >= 300 || first.Status != "published" || first.CommandAttempt == nil ||
			first.CommandAttempt.Status != "approved" || !first.CommandAttempt.Automatic || first.PublicRevision == nil || first.CanWithdraw {
			t.Fatalf("干净稿未返回系统批准：%d %s", res.Code, res.Body)
		}
		var stored entity.CommunityGuideAttempt
		must(db.Where("id=?", first.CommandAttempt.ID).Take(&stored).Error)
		if stored.Version != 2 || stored.DecidedAt == nil || stored.DecidedBy != nil {
			t.Fatalf("自动决定未准确记录：%+v", stored)
		}
		replay, err := submit(auto, clean, key)
		must(err)
		if replay.Version != first.Version || replay.CommandAttempt == nil || *replay.CommandAttempt != *first.CommandAttempt {
			t.Fatalf("同一回执变化：%+v", replay)
		}
		view, err := auto.PublicGuide(ctx, "", "", clean.ID)
		must(err)
		check, err := auto.AdminReview(ctx, reviewer, *first.AttemptID)
		must(err)
		if view.Title != clean.Title || view.Images == nil || len(*view.Images) != 2 || !check.Automatic || check.Status != "approved" {
			t.Fatalf("公开版或审核历史错误：%+v %+v", view, check)
		}
		revision := save(auto, clean.ID, first.Version, "校园绿道更新", "沿图书馆东侧慢行", b)
		next, err := submit(auto, revision, uuid.NewString())
		must(err)
		updated, err := auto.PublicGuide(ctx, "", "", clean.ID)
		must(err)
		if next.Status != "published" || next.CommandAttempt == nil || !next.CommandAttempt.Automatic ||
			updated.Title != revision.Title || (updated.RevisionPending == nil || *updated.RevisionPending) || !updated.FirstPublishedAt.Equal(view.FirstPublishedAt) ||
			updated.Images == nil || len(*updated.Images) != 1 || (*updated.Images)[0].ID != b {
			t.Fatalf("干净改稿未保持稳定公开资格及首发时间：%+v %+v", next, updated)
		}
		for _, draft := range []struct {
			title string
			body  string
			ids   []string
		}{
			{"含样例复核标记的标题", "沿小径步行", nil},
			{"公开路线名称", "正文含样例**复核**标记", nil},
			{"公开路线名称", "微信需要复核的验收标记", nil},
			{"公开路线名称", "正文\n![第一处](guide-image:" + a + ")\n![样例复核标记](guide-image:" + a + ")", []string{a}},
			{"公开路线名称", "正文\n![](guide-image:" + a + ")\n![微信需要复核的验收标记](guide-image:" + a + ")", []string{a}},
		} {
			old, err := auto.OwnDraft(ctx, author, "", clean.ID)
			must(err)
			risky := save(auto, clean.ID, old.Version, draft.title, draft.body, draft.ids...)
			pending, err := submit(auto, risky, uuid.NewString())
			must(err)
			oldView, err := auto.PublicGuide(ctx, "", "", clean.ID)
			must(err)
			if pending.Status != "pending" || pending.CommandAttempt == nil || pending.CommandAttempt.Automatic ||
				oldView.Title != revision.Title || (oldView.RevisionPending == nil || *oldView.RevisionPending) {
				t.Fatalf("命中后误公开改稿：%+v %+v", pending, oldView)
			}
			_, err = auto.ApplyDraftAction(ctx, author, uuid.NewString(), "", clean.ID, *pending.AttemptID,
				"withdraw", guide.VersionInput{ExpectedVersion: pending.Version})
			must(err)
		}
		for _, sample := range []struct {
			body string
			err  error
		}{
			{"微信明确拒绝的验收标记", command.ErrContentViolation},
			{"微信检测不可用验收标记", command.ErrUnavailable},
		} {
			row := save(auto, "", 0, "不可自动通过的样例", sample.body)
			_, err := submit(auto, row, uuid.NewString())
			expect(err, sample.err)
			_, err = auto.PublicGuide(ctx, "", "", row.ID)
			expect(err, command.ErrNotFound)
		}
		for _, status := range []string{"scanning", "failed", "rejected"} {
			id := upload()
			must(db.Model(&entity.CommunityGuideImage{}).Where("id=?", id).Update("status", status).Error)
			row := save(auto, "", 0, "带未过检配图的样例", "处理完成后再试", id)
			_, err := submit(auto, row, uuid.NewString())
			var invalid *command.LocatedRejection
			if !errors.As(err, &invalid) || invalid.Code != "GUIDE_IMAGE_"+strings.ToUpper(status) ||
				invalid.BlockIndex != nil || invalid.ImagePosition == nil || *invalid.ImagePosition != 0 {
				t.Fatalf("文末图阻断位置错误：%v", err)
			}
			_, err = auto.PublicGuide(ctx, "", "", row.ID)
			expect(err, command.ErrNotFound)
		}
		withoutDetector := save(service, "", 0, "缺少检测器的样例", "正常文字仍保留人工复核")
		manual, err := submit(service, withoutDetector, uuid.NewString())
		must(err)
		if manual.Status != "pending" || manual.CommandAttempt == nil || manual.CommandAttempt.Automatic {
			t.Fatalf("缺少检测器时误自动通过：%+v", manual)
		}
		must(db.Model(&entity.WordlistHead{}).Where("kind=?", "builtin").Update("effective_id", nil).Error)
		missingList := save(auto, "", 0, "词库未就绪的样例", "不会进入公开状态")
		_, err = submit(auto, missingList, uuid.NewString())
		expect(err, command.ErrUnavailable)
		_, err = auto.PublicGuide(ctx, "", "", missingList.ID)
		expect(err, command.ErrNotFound)
	})
}

func readGuideHTTPData[T any](t *testing.T, response *httptest.ResponseRecorder, status int) T {
	t.Helper()
	if response.Code != status {
		t.Fatalf("攻略请求返回 %d，应为 %d：%s", response.Code, status, response.Body)
	}
	var envelope struct {
		Code int
		Data T
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Code != 0 {
		t.Fatalf("攻略请求返回无效成功回执：%s，%v", response.Body, err)
	}
	return envelope.Data
}

func sameGuidePosition(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
