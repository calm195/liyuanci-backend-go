package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/execution/durable"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/publishingpolicy"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

type publishingFixtureAdapter struct{}

type publishingFixtureImageScanner struct{ t *testing.T }

func (s publishingFixtureImageScanner) Scan(_ context.Context, data []byte, media string) (bool, error) {
	if detected := http.DetectContentType(data); media != detected {
		s.t.Fatalf("审核图片实际格式 %s，应使用该格式而非 %s", detected, media)
	}
	return true, nil
}

func (publishingFixtureAdapter) Load(context.Context) (whisper.CatalogSnapshot, error) {
	return whisper.CatalogSnapshot{}, nil
}

func (publishingFixtureAdapter) Reserve(context.Context, string, string) (string, error) {
	return uuid.NewString(), nil
}

func (publishingFixtureAdapter) Release(context.Context, string) error { return nil }

func (publishingFixtureAdapter) Analyze(_ context.Context, in wish.Content) (moderation.Assessment, error) {
	return moderation.Assessment{Title: in.Title, RewardText: in.RewardText, Body: in.Body, Tags: in.IdentityTags, DetectorVersion: "synthetic"}, nil
}

func (publishingFixtureAdapter) AnalyzeWhisper(_ context.Context, _, body string, identity whisper.IdentityInput) (moderation.WhisperAssessment, error) {
	return moderation.WhisperAssessment{Body: body, Identity: identity, DetectorVersion: "synthetic"}, nil
}

func (publishingFixtureAdapter) ClassifyWhisperCapsule(context.Context, string) (moderation.MessageAssessment, error) {
	return moderation.MessageAssessment{DetectorVersion: "synthetic"}, nil
}

// TestPostgresContentPublishingPolicy 跑通发布、异步审核和切换边界，使用隔离库与合成分析器。
func TestPostgresContentPublishingPolicy(t *testing.T) {
	dsn := testconfig.Value("whisper_text_test_dsn")
	if dsn == "" {
		t.Skip("需隔离 PostgreSQL，由 make integration 启用")
	}
	db, _, _ := applicationDatabase(t, dsn)
	ctx, log := context.Background(), zap.NewNop()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	expect := func(e, want error) {
		t.Helper()
		if !errors.Is(e, want) {
			t.Fatalf("得到 %v，应为 %v", e, want)
		}
	}
	cfg := command.Config{Timeout: 8 * time.Second, LockTimeout: time.Second, ReceiptTTL: time.Hour, MaxAttempts: 3}
	service, err := publishingpolicy.New(db, log, cfg)
	must(err)
	router := httpapi.New(log, func(context.Context) error { return nil })
	must(httpapi.RegisterContentPublishingPolicy(router, service))
	actor := func(role, verification string) (string, string) {
		t.Helper()
		id, token := uuid.NewString(), uuid.NewString()
		hash := sha256.Sum256([]byte(token))
		session := entity.Session{ID: uuid.NewString(), TokenHash: hash[:], AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}
		if role == "" {
			must(db.Create(&entity.Account{ID: id, Nickname: "合成发布账号", Verification: verification}).Error)
			session.AccountID = &id
		} else {
			credential := "synthetic-publishing-" + id
			must(db.Create(&entity.AdminAccount{ID: id, CredentialRef: &credential}).Error)
			must(db.Create(&entity.AdminRoleBinding{AdminID: id, Role: role}).Error)
			session.AdminID = &id
		}
		must(db.Create(&session).Error)
		return id, token
	}
	_, admin := actor("super_admin", "")
	_, otherAdmin := actor("super_admin", "")
	_, reviewer := actor("review_operator", "")
	authorID, author := actor("", "unverified")
	readerID, reader := actor("", "pending")
	_, verified := actor("", "verified")

	invoke := func(method, path, token, key string, input any, want int) publishingpolicy.Snapshot {
		t.Helper()
		data, e := json.Marshal(input)
		must(e)
		request := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(data))
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		if key != "" {
			request.Header.Set("Idempotency-Key", key)
		}
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != want || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("策略响应 %d，应为 %d：%s", response.Code, want, response.Body.String())
		}
		var envelope struct{ Data publishingpolicy.Snapshot }
		must(json.Unmarshal(response.Body.Bytes(), &envelope))
		return envelope.Data
	}
	const adminPath = "/admin/content-publishing-policy"
	initial := invoke("GET", "/content-publishing-policy", "", "", nil, 200)
	if initial != (publishingpolicy.Snapshot{Version: 1, WhisperRequiresVerification: true, WishRequiresVerification: true}) {
		t.Fatalf("初始策略不符：%+v", initial)
	}
	invoke("GET", adminPath, "", "", nil, 401)
	invoke("GET", adminPath, reviewer, "", nil, 403)
	invoke("PUT", adminPath, admin, "missing-flags", map[string]int{"expected_version": 1}, 400)
	invoke("GET", adminPath, admin, "", nil, 200)
	save := func(version int64, post, comment bool) publishingpolicy.SaveInput {
		return publishingpolicy.SaveInput{
			ExpectedVersion: version, WhisperRequiresVerification: &post, WishRequiresVerification: &post,
			CommentRequiresVerification: &comment,
		}
	}
	invoke("PUT", adminPath, reviewer, "no-rights", save(1, false, false), 403)

	codec, err := securedata.New(local.Keys{Key: bytes.Repeat([]byte{71}, 32), Logger: log}, log)
	must(err)
	wishes, err := wish.NewService(db, log, codec, nil, wish.ServiceConfig{Command: cfg, ReceiptKey: bytes.Repeat([]byte{72}, 32)})
	must(err)
	adapter := publishingFixtureAdapter{}
	whispers, err := whisper.NewService(db, log, codec, adapter, adapter, moderation.WhisperReviewSink{Logger: log}, whisper.Config{
		Command: cfg, Enabled: true, ReceiptKey: bytes.Repeat([]byte{73}, 32), CursorKey: bytes.Repeat([]byte{74}, 32),
	})
	must(err)
	objects := &local.Objects{Root: t.TempDir(), Logger: log}
	wishes.SetImages(objects, publishingFixtureImageScanner{t}, nil)
	whispers.SetImages(objects, publishingFixtureImageScanner{t}, nil)
	content := &PublicContentOptions{}
	content.attachWhisper(whispers)
	must(content.register(router, wishes, false))
	must(httpapi.RegisterWishImages(router, wishes))
	httpapi.RegisterWhisperImages(router, whispers, nil)
	var picture bytes.Buffer
	must(png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 40, 40))))
	t.Run("学生配图直传签发与确认分别核验资格", func(t *testing.T) {
		account, token := actor("", "unverified")
		checkStudentImageAdmission(t, db, cfg, wishes, whispers, account, token, testconfig.ImageUploadFixture(picture.Bytes()))
	})
	wishInput := wish.ContentInput{Category: "help", Campus: "wushan", Body: "希望一起读书"}
	postInput := whisper.ContentInput{Body: "今天读了一本书", Identity: whisper.IdentityInput{Mode: "anonymous"}}
	_, err = wishes.Create(ctx, author, "default-wish", "", wishInput)
	expect(err, command.ErrVerificationRequired)
	_, err = whispers.CreatePost(ctx, author, uuid.NewString(), "", postInput)
	expect(err, command.ErrVerificationRequired)
	_, err = wishes.UploadImage(ctx, author, "image-denied", "", "image/png", bytes.NewReader(testconfig.ImageUploadFixture(picture.Bytes())))
	expect(err, command.ErrVerificationRequired)

	open := invoke("PUT", adminPath, admin, "open", save(1, false, false), 200)
	if open.Version != 2 || open.WhisperRequiresVerification || open.WishRequiresVerification {
		t.Fatalf("放开发布策略不符：%+v", open)
	}
	invoke("PUT", adminPath, otherAdmin, "stale", save(1, true, true), 409)
	wishImage, err := wishes.UploadImage(ctx, author, "wish-image", "", "image/png", bytes.NewReader(testconfig.ImageUploadFixture(picture.Bytes())))
	must(err)
	postImage, err := whispers.UploadImage(ctx, author, uuid.NewString(), "", "image/png", bytes.NewReader(testconfig.ImageUploadFixture(picture.Bytes())))
	must(err)
	t.Run("并发上传高像素 JPEG 和透明 PNG", func(t *testing.T) {
		const width, height = 4096, 3072
		random := rand.New(rand.NewSource(89))
		jpg := image.NewYCbCr(image.Rect(0, 0, width, height), image.YCbCrSubsampleRatio420)
		_, _ = random.Read(jpg.Y[:width*1024])
		for i := range jpg.Cb {
			jpg.Cb[i], jpg.Cr[i] = 128, 128
		}
		transparent := image.NewNRGBA(image.Rect(0, 0, height, width))
		_, _ = random.Read(transparent.Pix[:height*200*4])
		var jpegData, pngData bytes.Buffer
		must(jpeg.Encode(&jpegData, jpg, &jpeg.Options{Quality: 85}))
		must(png.Encode(&pngData, transparent))
		for _, data := range [][]byte{jpegData.Bytes(), pngData.Bytes()} {
			if size := len(data); size < 2<<20 || size > 4<<20 {
				t.Fatalf("测试图片大小不在 2–4 MiB 内：%d", size)
			}
		}
		upload := func(path, token, key, media string, data []byte) *httptest.ResponseRecorder {
			var body bytes.Buffer
			writer := multipart.NewWriter(&body)
			part, e := writer.CreatePart(textproto.MIMEHeader{
				"Content-Disposition": {`form-data; name="file"; filename="fixture"`},
				"Content-Type":        {media},
			})
			if e != nil {
				panic(e)
			}
			_, _ = part.Write(data)
			_ = writer.Close()
			request := httptest.NewRequest(http.MethodPost, path, &body)
			request.Header.Set("Content-Type", writer.FormDataContentType())
			request.Header.Set("Authorization", "Bearer "+token)
			request.Header.Set("Idempotency-Key", key)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			return response
		}
		const wishPath, whisperPath = "/api/v1/wish-images", "/api/v1/me/whispers/images"
		wishKey, whisperKey := uuid.NewString(), uuid.NewString()
		wishResult, whisperResult := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
		go func() { wishResult <- upload(wishPath, reader, wishKey, "image/jpeg", jpegData.Bytes()) }()
		go func() { whisperResult <- upload(whisperPath, verified, whisperKey, "image/png", pngData.Bytes()) }()
		responseID := func(response *httptest.ResponseRecorder) string {
			t.Helper()
			var envelope struct{ Data struct{ ID string } }
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &envelope) != nil || envelope.Data.ID == "" {
				t.Fatalf("上传未收到有效回执：%d %s", response.Code, response.Body.String())
			}
			return envelope.Data.ID
		}
		health := httptest.NewRecorder()
		router.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if health.Code != http.StatusOK {
			t.Fatalf("并发上传时健康检查返回 %d", health.Code)
		}
		wishID, whisperID := responseID(<-wishResult), responseID(<-whisperResult)
		if responseID(upload(wishPath, reader, wishKey, "image/jpeg", jpegData.Bytes())) != wishID ||
			responseID(upload(whisperPath, verified, whisperKey, "image/png", pngData.Bytes())) != whisperID {
			t.Fatal("并发上传的同键重试生成了不同图片")
		}
		jpegPreview, e := wishes.ReadImageVariant(ctx, reader, "", wishID, "", "preview")
		must(e)
		config, e := jpeg.DecodeConfig(bytes.NewReader(jpegPreview))
		must(e)
		if config.Width != 1600 || config.Height != 1200 {
			t.Fatalf("JPEG 展示图比例变化：%+v", config)
		}
		pngPreview, e := whispers.ReadImage(ctx, verified, "", whisperID, "", 0, "preview")
		must(e)
		image, e := png.Decode(bytes.NewReader(pngPreview))
		must(e)
		if image.Bounds().Dy() != 1600 || image.Bounds().Dx() != 1200 {
			t.Fatalf("PNG 展示图比例变化：%v", image.Bounds())
		}
		if _, _, _, alpha := image.At(100, 300).RGBA(); alpha != 0 {
			t.Fatal("PNG 展示图没有保留透明像素")
		}
	})
	t.Run("JPEG 配图兼容旧 PNG 对象与上传回执", func(t *testing.T) {
		var encoded bytes.Buffer
		pixels := image.NewRGBA(image.Rect(0, 0, 40, 40))
		for y := 0; y < 40; y++ {
			for x := 0; x < 40; x++ {
				pixels.SetRGBA(x, y, color.RGBA{R: uint8(x * 6), G: uint8(y * 6), A: 255})
			}
		}
		if err := jpeg.Encode(&encoded, pixels, nil); err != nil {
			t.Fatal(err)
		}
		jpegBytes := testconfig.ImageUploadFixture(encoded.Bytes())
		legacy, _, err := imageinput.NormalizeUpload(bytes.NewReader(jpegBytes), "image/jpeg", 4<<20, imageinput.ContentMaxPixels)
		if err != nil {
			t.Fatal(err)
		}

		type uploadFunc func(key, media string, data []byte) (string, error)
		type readFunc func(id, variant string) ([]byte, error)
		check := func(t *testing.T, upload uploadFunc, read readFunc) {
			t.Helper()
			key := uuid.NewString()
			legacyID, err := upload(key, "image/png", testconfig.ImageUploadFixture(legacy))
			if err != nil {
				t.Fatal(err)
			}
			replayID, err := upload(key, "image/jpeg", jpegBytes)
			if err != nil || replayID != legacyID {
				t.Fatalf("旧 JPEG 上传回执未复用 PNG 对象：%s %v", replayID, err)
			}
			key = uuid.NewString()
			jpegID, err := upload(key, "image/jpeg", jpegBytes)
			if err != nil || jpegID == legacyID {
				t.Fatalf("新 JPEG 未写入独立对象：%s %v", jpegID, err)
			}
			replayID, err = upload(key, "image/jpeg", jpegBytes)
			if err != nil || replayID != jpegID {
				t.Fatalf("新 JPEG 幂等回执未复用：%s %v", replayID, err)
			}
			for id, media := range map[string]string{legacyID: "image/png", jpegID: "image/jpeg"} {
				for _, variant := range []string{"", "thumbnail", "preview"} {
					data, err := read(id, variant)
					if err != nil || variant == "" && http.DetectContentType(data) != media {
						t.Fatalf("配图读取失败 %s %q：%v", media, variant, err)
					}
				}
			}
		}
		t.Run("心愿", func(t *testing.T) {
			check(t, func(key, media string, data []byte) (string, error) {
				out, err := wishes.UploadImage(ctx, author, key, "", media, bytes.NewReader(data))
				return out.ID, err
			}, func(id, variant string) ([]byte, error) {
				return wishes.ReadImageVariant(ctx, author, "", id, "", variant)
			})
		})
		t.Run("悄悄话", func(t *testing.T) {
			check(t, func(key, media string, data []byte) (string, error) {
				out, err := whispers.UploadImage(ctx, author, key, "", media, bytes.NewReader(data))
				return out.ID, err
			}, func(id, variant string) ([]byte, error) {
				return whispers.ReadImage(ctx, author, "", id, "", 0, variant)
			})
		})
	})
	summary, err := imageStorage(ctx, db)
	must(err)
	if len(summary) != 5 {
		t.Fatal("存储盘点未覆盖五类图片")
	}
	for _, item := range summary {
		if item.TotalBytes < item.IndexBytes || ((item.Kind == "wish" || item.Kind == "whisper") && (item.ObjectRefs == 0 || item.VariantRefs == 0)) {
			t.Fatal("聚合数量或体积错误", item)
		}
	}
	inventory, err := loadImageInventory(ctx, db)
	must(err)
	for _, id := range []string{wishImage.ID, postImage.ID} {
		if !slices.ContainsFunc(inventory.Images, func(row imageInventoryRow) bool {
			return row.ID == id && row.State == "installed" && row.ScanState == "approved" && row.ObjectVersion != ""
		}) {
			t.Fatal("只读盘点未找到已安装图片", id)
		}
	}
	wishes.SetPublicImageCheck(func(context.Context, string, string, int, []byte) error {
		return command.ErrMediaReviewPending
	})
	wishImage, err = wishes.UploadImage(ctx, author, "wish-image-async", "", "image/png", bytes.NewReader(testconfig.ImageUploadFixture(picture.Bytes())))
	must(err)
	if wishImage.ScanState != "pending" {
		t.Fatal("待审上传应即时返回可保存的图片回执")
	}
	wishInput.ImageIDs = []string{wishImage.ID}
	postInput.ImageIDs = []string{postImage.ID}
	wishDraft, err := wishes.Create(ctx, author, "wish-draft", "", wishInput)
	must(err)
	postDraft, err := whispers.CreatePost(ctx, author, uuid.NewString(), "", postInput)
	must(err)
	wishPending, err := wishes.SubmitForPublication(ctx, author, "wish-submit", "", wishDraft.ID, wishDraft.Version, wishDraft.ContentVersion)
	must(err)
	_, err = whispers.ChangePost(ctx, author, uuid.NewString(), "", postDraft.ID, "submit", whisper.PostInput{ExpectedVersion: postDraft.Version})
	must(err)

	closed := invoke("PUT", adminPath, admin, "close", save(2, true, false), 200)
	if closed.Version != 3 || !closed.WhisperRequiresVerification || !closed.WishRequiresVerification {
		t.Fatalf("恢复发布限制后公开版本不符：%+v", closed)
	}
	if replay := invoke("PUT", adminPath, admin, "open", save(1, false, false), 200); replay != open {
		t.Fatal("同键保存未返回原版本")
	}
	if replay, failure := wishes.Create(ctx, author, "wish-draft", "", wishInput); failure != nil || replay.ID != wishDraft.ID {
		t.Fatalf("恢复限制后未能读取原草稿回执：%+v %v", replay, failure)
	}
	if _, err = wishes.UploadImage(ctx, author, "wish-image", "", "image/png", bytes.NewReader(testconfig.ImageUploadFixture(picture.Bytes()))); err != nil {
		t.Fatal("旧图片回执应可继续读取", err)
	}
	_, err = wishes.Create(ctx, author, "new-draft", "", wishInput)
	expect(err, command.ErrVerificationRequired)

	review, err := moderation.New(db, log, codec, moderation.Config{Command: cfg, CursorKey: bytes.Repeat([]byte{75}, 32), MaxEntries: 50})
	must(err)
	for _, kind := range []string{"crisis", "school", "ordinary_violation"} {
		wordlist, e := review.CreateWordlist(ctx, admin, uuid.NewString(), "", moderation.WordlistInput{
			Kind: kind, Entries: []string{"独立合成触发短语"}, ExpectedVersion: 1,
		})
		must(e)
		var head entity.WordlistHead
		must(db.Where("kind=?", kind).Take(&head).Error)
		_, e = review.PublishWordlist(ctx, admin, uuid.NewString(), "", wordlist.ID, moderation.WordlistPublish{
			ExpectedVersion: wordlist.Version, ExpectedHeadVersion: head.Version,
		})
		must(e)
	}
	workers := moderation.WorkerConfig{
		AnalysisTimeout: time.Second,
		Consumer:        durable.ConsumerConfig{Timeout: 8 * time.Second, LockTimeout: time.Second, RetryDelay: time.Millisecond, MaxAttempts: 3},
	}
	wishWorker, err := moderation.NewWorker(db, log, codec, adapter, workers)
	must(err)
	whisperWorker, err := moderation.NewWhisperWorker(db, log, codec, adapter, adapter, workers)
	must(err)
	apply := func(process func(context.Context) (durable.Consumption, error)) {
		t.Helper()
		out, e := process(ctx)
		if e != nil || !out.Applied {
			t.Fatalf("异步审核未完成：%+v %v", out, e)
		}
	}
	waiting, err := wishWorker.ProcessNext(ctx)
	must(err)
	if !waiting.Deferred || waiting.Applied {
		t.Fatalf("图片回调前心愿审核应等候：%+v", waiting)
	}
	var wishWork entity.WorkItem
	must(db.Table("public.work_items AS w").Select("w.*").
		Joins("JOIN public.moderation_tasks t ON t.id=w.target_id").
		Joins("JOIN public.content_registry c ON c.id=t.content_id").
		Where("c.kind='wish' AND c.entity_id=?", wishPending.ID).Take(&wishWork).Error)
	if wishWork.Attempts != 0 {
		t.Fatalf("等候图片审核消耗了技术重试：%+v", wishWork)
	}
	must(wish.RecordImageReview(ctx, db, authorID, wishImage.ID, "approved"))
	must(db.Model(&wishWork).Update("next_at", time.Now()).Error)
	apply(wishWorker.ProcessNext)
	apply(whisperWorker.ProcessNext)
	var postTask entity.ModerationTask
	must(db.Table("public.moderation_tasks AS t").Select("t.*").
		Joins("JOIN public.content_registry c ON c.id=t.content_id").
		Where("c.kind='whisper_post' AND c.entity_id=?", postDraft.ID).Take(&postTask).Error)
	if postTask.Status != "human_required" {
		t.Fatalf("带图悄悄话应进入人工审核，当前状态 %s", postTask.Status)
	}
	decision, err := review.DecideWhisper(ctx, reviewer, "approve-image-post", "", postTask.ID, moderation.WhisperReviewCommand{
		ExpectedVersion: postTask.Version, ExpectedContentVersion: postTask.ContentVersion, Decision: "approved",
	})
	must(err)
	if decision.BusinessOutcome != "published" {
		t.Fatalf("带图悄悄话未审核公开：%+v", decision)
	}
	w, err := wishes.Detail(ctx, verified, "", wishPending.ID)
	must(err)
	if w.Public == nil || len(w.Public.Images) != 1 || !w.ApplicationRequiresOwnerVerification || slices.Contains(w.AllowedActions, "postWishesIdApplications") {
		t.Fatalf("公开心愿图文或既有应愿条件不符：%+v", w)
	}
	value, err := whispers.GetPost(whisper.WithMediaProjection(ctx), reader, "", postDraft.ID, false)
	must(err)
	p := value.(whisper.PublicPost)
	if len(p.Images) != 1 || p.Images[0].ID != postImage.ID {
		t.Fatalf("带图悄悄话公开投影不符：%+v", p.Images)
	}
	if imageBytes, failure := whispers.ReadImage(ctx, "", "", postImage.ID, p.ID, p.ContentVersion, ""); failure != nil || len(imageBytes) == 0 {
		t.Fatalf("已公开悄悄话图片不可读取：%v", failure)
	}
	must(db.Create(&entity.ReportType{Code: "synthetic_policy", Label: "合成举报类型", Published: true}).Error)
	expectReport := func(source moderation.WhisperRef, body string) {
		t.Helper()
		ack, failure := review.CreateWhisperReport(ctx, verified, uuid.NewString(), "", moderation.WhisperReportInput{
			Source: source, TypeCode: "synthetic_policy",
		})
		must(failure)
		detail, failure := review.WhisperReport(ctx, reviewer, "", ack.ID)
		must(failure)
		if detail.Body != body {
			t.Fatalf("举报正文应来自已公开版本：%+v", detail)
		}
	}
	expectReport(moderation.WhisperRef{Kind: "whisper_post", ID: p.ID, ContentVersion: p.ContentVersion}, postInput.Body)
	if !slices.Contains(p.AllowedActions, "whisperCommentCreate") {
		t.Fatal("未认证作者已公开悄悄话的暖评资格不符")
	}
	w, err = wishes.Detail(ctx, reader, "", wishPending.ID)
	must(err)
	if !slices.Contains(w.AllowedActions, "wishCommentCreate") {
		t.Fatal("仅登录的心愿评论人丢失默认资格")
	}
	wc := wish.CommentInput{Body: "愿阅读顺利", ExpectedPostVersion: w.Version, ExpectedCommentsEpoch: w.CommentsEpoch}
	pc := whisper.CommentInput{
		ContentInput:        whisper.ContentInput{Body: "这本书也不错", Identity: whisper.IdentityInput{Mode: "anonymous"}},
		ExpectedPostVersion: p.Version, ExpectedCommentsEpoch: p.CommentsEpoch,
	}
	welcome, err := wishes.SaveComment(ctx, reader, "wish-comment", "", w.ID, "", wc)
	must(err)
	warm, err := whispers.SaveComment(ctx, reader, uuid.NewString(), "", p.ID, "", pc)
	must(err)
	invoke("PUT", adminPath, admin, "comments-closed", save(3, true, true), 200)
	if replay, failure := wishes.SaveComment(ctx, reader, "wish-comment", "", w.ID, "", wc); failure != nil || replay.ID != welcome.ID {
		t.Fatalf("恢复评论认证后原评论回执错误：%+v %v", replay, failure)
	}
	_, err = wishes.SaveComment(ctx, reader, "new-wish-comment", "", w.ID, "", wc)
	expect(err, command.ErrVerificationRequired)
	_, err = whispers.SaveComment(ctx, reader, uuid.NewString(), "", p.ID, "", pc)
	expect(err, command.ErrVerificationRequired)
	apply(wishWorker.ProcessNext)
	apply(whisperWorker.ProcessNext)
	expectReport(moderation.WhisperRef{Kind: "whisper_comment", ID: warm.ID, ContentVersion: warm.ContentVersion}, pc.Body)
	w, err = wishes.Detail(ctx, author, "", w.ID)
	must(err)
	if w.CommentCount != 1 || slices.Contains(w.AllowedActions, "wishCommentCreate") || !slices.Contains(w.AllowedActions, "postWishesIdWithdraw") {
		t.Fatalf("已受理评论或本人撤回资格不符：%+v", w)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, token := range []string{admin, otherAdmin} {
		go func() {
			<-start
			_, failure := service.Save(ctx, token, uuid.NewString(), "", save(4, true, false))
			results <- failure
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first == nil {
		expect(second, command.ErrVersionConflict)
	} else {
		expect(first, command.ErrVersionConflict)
		must(second)
	}
	var logs int64
	must(db.Model(&entity.ContentPublishingPolicyAction{}).Count(&logs).Error)
	if logs != 4 {
		t.Fatalf("期待 4 次真实策略变更，有 %d 条审计", logs)
	}
	var verification string
	must(db.Model(&entity.Account{}).Where("id=?", authorID).Select("verification").Scan(&verification).Error)
	if verification != "unverified" {
		t.Fatal("不得因发布放行修改学生认证状态")
	}
	checkBadges := func(readCtx context.Context, want bool) {
		t.Helper()
		wishDetail, failure := wishes.Detail(readCtx, verified, "", w.ID)
		must(failure)
		postDetail, failure := whispers.GetPost(readCtx, verified, "", p.ID, false)
		must(failure)
		wishComments, failure := wishes.ListComments(readCtx, "", "", w.ID, false, wish.CommentQuery{})
		must(failure)
		postComments, failure := whispers.ListComments(readCtx, "", "", p.ID, false, whisper.Query{})
		must(failure)
		whisperComments := postComments.(whisper.Page[whisper.PublicComment])
		if wishDetail.Public == nil || wishDetail.Public.AuthorUnverified != want || postDetail.(whisper.PublicPost).AuthorUnverified != want ||
			len(wishComments.Items) != 1 || wishComments.Items[0].AuthorUnverified != want ||
			len(whisperComments.Items) != 1 || whisperComments.Items[0].AuthorUnverified != want {
			t.Fatalf("公开心愿、悄悄话及两类评论的未认证标签应为 %t", want)
		}
	}
	checkBadges(ctx, false)
	badgeCtx := contentquery.WithAuthorVerificationBadge(ctx, true)
	checkBadges(badgeCtx, true)
	must(db.Model(&entity.Account{}).Where("id IN ?", []string{authorID, readerID}).Update("verification", "verified").Error)
	checkBadges(badgeCtx, false)
	_, err = wishes.Withdraw(ctx, author, "old-wish-remove", "", w.ID, w.Version)
	must(err)
}
