package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http/httptest"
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
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

type publishingFixtureAdapter struct{}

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
	wishes.SetImages(objects, local.Scanner{Logger: log}, nil)
	whispers.SetImages(objects, local.Scanner{Logger: log}, nil)
	var picture bytes.Buffer
	must(png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 40, 40))))
	wishInput := wish.ContentInput{Category: "help", Campus: "wushan", Body: "希望一起读书"}
	postInput := whisper.ContentInput{Body: "今天读了一本书", Identity: whisper.IdentityInput{Mode: "anonymous"}}
	_, err = wishes.Create(ctx, author, "default-wish", "", wishInput)
	expect(err, command.ErrVerificationRequired)
	_, err = whispers.CreatePost(ctx, author, uuid.NewString(), "", postInput)
	expect(err, command.ErrVerificationRequired)
	_, err = wishes.UploadImage(ctx, author, "image-denied", "", "image/png", bytes.NewReader(picture.Bytes()))
	expect(err, command.ErrVerificationRequired)

	open := invoke("PUT", adminPath, admin, "open", save(1, false, false), 200)
	if open.Version != 2 || open.WhisperRequiresVerification || open.WishRequiresVerification {
		t.Fatalf("放开发布策略不符：%+v", open)
	}
	invoke("PUT", adminPath, otherAdmin, "stale", save(1, true, true), 409)
	wishImage, err := wishes.UploadImage(ctx, author, "wish-image", "", "image/png", bytes.NewReader(picture.Bytes()))
	must(err)
	postImage, err := whispers.UploadImage(ctx, author, uuid.NewString(), "", "image/png", bytes.NewReader(picture.Bytes()))
	must(err)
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
	if _, err = wishes.UploadImage(ctx, author, "wish-image", "", "image/png", bytes.NewReader(picture.Bytes())); err != nil {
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
