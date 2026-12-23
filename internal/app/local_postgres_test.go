package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"image"
	"image/png"
	"mime/multipart"
	"net/http/httptest"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/config"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/blockpolicy"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/privacy"
	"github.com/calm195/liyuanci-backend-go/internal/modules/safety"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

// TestPostgresLocalBusiness 验证真实PG/Redis下单登录身份、组合API、人工树洞消费、岗位隔离及文件日志恢复。
// 学生身份为隔离fixture，不替代真实wx.login；无外部审核、通知或清理供应商。
func TestPostgresLocalBusiness(t *testing.T) {
	dsn, redisAddress := testconfig.Value("whisper_text_test_dsn"), testconfig.Value("whisper_redis_test_address")
	if dsn == "" || redisAddress == "" {
		t.Skip("需显式隔离PG/Redis，make integration覆盖")
	}
	ctx, log := context.Background(), zap.NewNop()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal("本地业务验证失败", e)
		}
	}
	root, shared, _ := applicationDatabase(t, dsn)
	must(blockpolicy.Enable(ctx, root, log))
	for _, kind := range []string{"crisis", "school", "ordinary_violation"} {
		id := uuid.NewString()
		must(root.Create(&entity.WordlistVersion{ID: id, Type: kind, Version: 2, Status: "published"}).Error)
		if kind == "ordinary_violation" {
			// 当前策略先命中词库才调用本地人工适配；两条原文夹具共用该词。
			must(root.Create(&entity.WordlistEntry{ID: uuid.NewString(), VersionID: id, Entry: "原文", Action: kind}).Error)
		}
		must(root.Exec("UPDATE wordlist_heads SET effective_id=?,version=3 WHERE kind=?", id, kind).Error)
	}
	dir := t.TempDir()
	must(os.Chmod(dir, 0700))
	objects := filepath.Join(dir, "objects")
	must(os.Mkdir(objects, 0700))
	dc := DevelopmentSettings{
		LocalTest:           true,
		DatabaseDSN:         shared,
		JournalFile:         filepath.Join(dir, "journal.json"),
		AdminPassword:       "isolated-local-password",
		AdminCreatePassword: "isolated-new-admin-secret",
		ObjectDirectory:     objects,
	}
	devDoc := config.Defaults()
	devDoc.MasterKey = bytes.Repeat([]byte{94}, 32)
	devDoc.Mode = "development"
	devDoc.Database = databaseSettings(shared)
	devDoc.Database.TimeZone = "Asia/Shanghai"
	devDoc.Redis.Enabled, devDoc.Redis.Address = true, redisAddress
	devDoc.Business.AdminPassword = dc.AdminPassword
	devDoc.Business.AdminCreatePassword = dc.AdminCreatePassword
	devDoc.Business.Runtime.JournalFile = dc.JournalFile
	devDoc.Business.Runtime.ObjectDirectory = dc.ObjectDirectory
	common := filepath.Join(dir, "common.yaml")
	must(os.WriteFile(common, mustYAML(t, devDoc), 0600))
	devPath := filepath.Join(dir, "development.yaml")
	must(os.WriteFile(devPath, []byte("environment: development\n"), 0600))
	dc, e := loadDevelopmentFixture(t, devPath)
	must(e)
	must(InitializeDevelopment(ctx, dc, log, "local-root"))
	cfg := testSettings()
	cfg.LocalTest = true
	cfg.DatabaseDSN = shared
	cfg.JournalFile = dc.JournalFile
	cfg.ResourcesFile = ""
	path := filepath.Join(dir, "whispers.yaml")
	devDoc.Whispers = cfg
	must(os.WriteFile(common, mustYAML(t, devDoc), 0600))
	must(os.WriteFile(path, []byte("environment: development\n"), 0600))
	loaded, e := config.Load(path)
	must(e)
	cfg, e = config.ValidateWhispers(loaded.Whispers, "integration")
	must(e)
	if !bytes.Equal(cfg.WrapKey, dc.WrapKey) || !bytes.Equal(cfg.RecoveryWrapKey, dc.RecoveryWrapKey) ||
		!bytes.Equal(cfg.PrivacyKey, privacy.DeriveKey(dc.WishKey)) ||
		!bytes.Equal(cfg.SafetyKey, safety.DeriveKey(dc.WishKey)) {
		t.Fatal("本地组合API密钥不一致")
	}
	client := redis.NewClient(&redis.Options{Addr: redisAddress})
	defer client.Close()
	publicContent := &PublicContentOptions{
		mediaCheck: func(context.Context, string, string, int, []byte) error {
			return command.ErrMediaReviewPending
		},
	}
	router, closeApp, e := OpenDevelopment(ctx, "integration", dc, client, log, func(context.Context) error { return nil }, publicContent)
	must(e)
	defer closeApp()
	app, e := OpenWhispers(ctx, cfg, client, log)
	must(e)
	defer app.Close()
	publicContent.AttachWhispers(app)
	var codePage, codeScene, codeEnv string
	app.services.service.SetShareCodes(whisperCodeFixture(func(_ context.Context, page, scene, env string) ([]byte, error) {
		codePage, codeScene, codeEnv = page, scene, env
		return []byte("synthetic-code"), nil
	}))
	must(app.Register(router))
	publicContent.wishes.SetShareCodes(whisperCodeFixture(func(_ context.Context, page, scene, env string) ([]byte, error) {
		if page != "pages/index/index" || scene != "77000000000040008000000000000002" || env != "trial" {
			t.Fatal("品牌码未绑定首页")
		}
		return []byte("brand"), nil
	}))
	for _, tc := range []struct {
		revision, token string
		status          int
	}{{"0", "", 200}, {"1", "", 409}, {"", "", 400}, {"0", "invalid", 401}} {
		req := httptest.NewRequest("GET", "/api/v1/brand/share-code?env_version=trial", nil)
		if tc.revision != "" {
			req.Header.Set("X-Share-Config-Revision", tc.revision)
		}
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, req)
		if recorder.Code != tc.status || recorder.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("品牌取码结果异常 %d %s", recorder.Code, recorder.Body)
		}
	}
	request := func(method, path, token string, in, out any, status int) {
		t.Helper()
		raw := []byte{}
		if in != nil {
			raw = mustJSON(t, in)
		}
		req := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", uuid.NewString())
		req.Header.Set("X-Whisper-Media-Version", "1")
		req.Header.Set("X-Whisper-Anonymous-Name-Version", "1")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s got=%d expected=%d body=%s", method, path, w.Code, status, w.Body.String())
		}
		if out != nil {
			var envelope struct{ Data json.RawMessage }
			must(json.Unmarshal(w.Body.Bytes(), &envelope))
			must(json.Unmarshal(envelope.Data, out))
		}
	}
	var admin struct{ Token string }
	request(
		"POST",
		"/admin/sessions",
		"",
		map[string]string{"login_name": "local-root", "password": dc.AdminPassword},
		&admin,
		200,
	)
	for _, a := range []struct {
		name, role string
		want       int
	}{{"review", "review_operator", 403}, {"crisis", "crisis_operator", 200}} {
		request(
			"POST",
			"/admin/accounts",
			admin.Token,
			map[string]any{"login_name": a.name, "roles": []string{a.role}, "reason": "隔离测试岗位"},
			nil,
			201,
		)
		request(
			"POST",
			"/admin/sessions",
			"",
			map[string]string{"login_name": a.name, "password": dc.AdminPassword},
			nil,
			401,
		)
		var session struct{ Token string }
		request(
			"POST",
			"/admin/sessions",
			"",
			map[string]string{"login_name": a.name, "password": dc.AdminCreatePassword},
			&session,
			200,
		)
		request("GET", "/admin/crisis-cases", session.Token, nil, nil, a.want)
	}
	actor, token := uuid.NewString(), uuid.NewString()
	must(root.Create(&entity.Account{ID: actor, Nickname: "本地合成账号", Verification: "verified"}).Error)
	hash := sha256.Sum256([]byte(token))
	must(root.Exec(
		"INSERT INTO public.sessions(id,account_id,token_hash,auth_epoch,expires_at) VALUES (?,?,?,1,clock_timestamp()+interval '1 hour')",
		uuid.NewString(),
		actor,
		hash[:],
	).Error)
	request("GET", "/me", token, nil, nil, 200)
	request("GET", "/admin/wordlists", token, nil, nil, 401)
	uploadImage := func(token, key, media string, data []byte, expected int) whisper.Image {
		t.Helper()
		var imageBody bytes.Buffer
		upload := multipart.NewWriter(&imageBody)
		header := textproto.MIMEHeader{"Content-Disposition": {`form-data; name="file"; filename="sample.png"`}, "Content-Type": {media}}
		part, e := upload.CreatePart(header)
		must(e)
		_, e = part.Write(data)
		must(e)
		must(upload.Close())
		req := httptest.NewRequest("POST", "/api/v1/me/whispers/images", bytes.NewReader(imageBody.Bytes()))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("Content-Type", upload.FormDataContentType())
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != expected {
			t.Fatalf("悄悄话图片上传失败: %d %s", response.Code, response.Body.String())
		}
		var decoded struct{ Data whisper.Image }
		if expected == 200 {
			must(json.Unmarshal(response.Body.Bytes(), &decoded))
		}
		return decoded.Data
	}
	pngImage := func(width, height int) []byte {
		t.Helper()
		var data bytes.Buffer
		must(png.Encode(&data, image.NewGray(image.Rect(0, 0, width, height))))
		return testconfig.ImageUploadFixture(data.Bytes())
	}
	validImage := pngImage(21, 21)
	uploadImage(token, uuid.NewString(), "image/png", pngImage(20, 21), 400)
	uploadImage(token, uuid.NewString(), "image/jpeg", validImage, 400)
	uploadImage(token, uuid.NewString(), "image/png", make([]byte, whisper.ImageMaxBytes+1), 400)
	uploadImage(token, uuid.NewString(), "image/png", pngImage(4097, 4096), 400)
	uploadKey := uuid.NewString()
	uploaded := uploadImage(token, uploadKey, "image/png", validImage, 200)
	if replay := uploadImage(token, uploadKey, "image/png", validImage, 200); replay.ID != uploaded.ID {
		t.Fatal("图片重试产生重复引用")
	}
	if uploaded.ScanState != "pending" {
		t.Fatal("等待回调的上传未返回稳定草稿附件")
	}
	request("GET", strings.TrimPrefix(uploaded.URL, "/api/v1"), token, nil, nil, 200)
	request("GET", strings.TrimPrefix(uploaded.URL, "/api/v1"), "", nil, nil, 401)
	otherActor, otherToken := uuid.NewString(), uuid.NewString()
	must(root.Create(&entity.Account{ID: otherActor, Nickname: "另一合成账号", Verification: "verified"}).Error)
	otherHash := sha256.Sum256([]byte(otherToken))
	must(root.Create(&entity.Session{ID: uuid.NewString(), AccountID: &otherActor, TokenHash: otherHash[:], AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}).Error)
	request("GET", strings.TrimPrefix(uploaded.URL, "/api/v1"), otherToken, nil, nil, 404)
	request("POST", "/me/whispers/posts", otherToken,
		whisper.ContentInput{Body: "关联其他账号的图片", Identity: whisper.IdentityInput{Mode: "anonymous"}, ImageIDs: []string{uploaded.ID}},
		nil, 400)
	var post whisper.OwnerPost
	request(
		"POST",
		"/me/whispers/posts",
		token,
		whisper.ContentInput{Body: "本地图片人工审核", Identity: whisper.IdentityInput{Mode: "anonymous"}, ImageIDs: []string{uploaded.ID}},
		&post,
		201,
	)
	if len(post.Images) != 1 || post.Images[0].ScanState != "pending" {
		t.Fatal("待检附件未随草稿回读")
	}
	request(
		"POST",
		"/me/whispers/posts/"+post.ID+"/submit",
		token,
		map[string]int64{"expected_version": post.Version},
		&post,
		202,
	)
	workCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- runContentSettings(workCtx, cfg, "integration", log, false) }()
	stopped := false
	defer func() {
		if stopped {
			return
		}
		cancel()
		select {
		case e := <-done:
			must(e)
		case <-time.After(10 * time.Second):
			t.Error("本地worker未退出")
		}
	}()
	wait := func(fn func() bool) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if fn() {
				return
			}
			time.Sleep(30 * time.Millisecond)
		}
		t.Fatal("本地任务超时")
	}
	approve := func(kind, id string) {
		t.Helper()
		var task entity.ModerationTask
		wait(func() bool {
			return root.Table("moderation_tasks t").Select("t.*").Joins("JOIN content_registry c ON c.id=t.content_id").Where(
				"c.kind=? AND c.entity_id=? AND t.status='human_required'",
				kind,
				id,
			).Take(&task).Error == nil
		})
		request("GET", "/admin/whispers/reviews/"+task.ID, admin.Token, nil, nil, 200)
		request(
			"POST",
			"/admin/whispers/reviews/"+task.ID+"/decision",
			admin.Token,
			moderation.WhisperReviewCommand{
				ExpectedVersion:        task.Version,
				ExpectedContentVersion: task.ContentVersion,
				Decision:               "approved",
			},
			nil,
			200,
		)
	}
	wait(func() bool {
		var delayed int64
		must(root.Raw(`SELECT count(*) FROM public.work_items w JOIN public.moderation_tasks t ON t.id=w.target_id
			JOIN public.content_registry c ON c.id=t.content_id WHERE c.kind='whisper_post' AND c.entity_id=?
			AND w.status='pending' AND w.attempts=0 AND w.version>1 AND t.status='pending'`, post.ID).Scan(&delayed).Error)
		return delayed > 0
	})
	request("GET", "/whispers/posts/"+post.ID, "", nil, nil, 404)
	must(whisper.RecordImageReview(ctx, root, actor, uploaded.ID, "approved"))
	must(whisper.RecordImageReview(ctx, root, actor, uploaded.ID, "rejected"))
	approve("whisper_post", post.ID)
	var public whisper.PublicPost
	request("GET", "/whispers/posts/"+post.ID, "", nil, &public, 200)
	if public.Body != "本地图片人工审核" || len(public.Images) != 1 || public.Images[0].ID != uploaded.ID {
		t.Fatal("已审图文投影不完整")
	}
	listed := func(path, viewerToken string) (whisper.PublicPost, bool) {
		t.Helper()
		var page whisper.Page[whisper.PublicPost]
		request("GET", path, viewerToken, nil, &page, 200)
		for _, item := range page.Items {
			if item.ID == post.ID {
				return item, true
			}
		}
		return whisper.PublicPost{}, false
	}
	for _, query := range []string{"", "?sort=hot&keyword=本地图片"} {
		item, exists := listed("/whispers/posts"+query, "")
		if !exists || item.ContentVersion != public.ContentVersion || !slices.Equal(item.Images, public.Images) {
			t.Fatalf("列表未投影原帖当前版本的缩略图信息，query=%q", query)
		}
	}
	t.Run("旧包公开列表维持原响应结构", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/whispers/posts", nil)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != 200 || !strings.Contains(res.Body.String(), post.ID) || strings.Contains(res.Body.String(), "\"images\"") {
			t.Fatal("未协商图片能力的公开列表返回异常", res.Code)
		}
	})
	oldImage := strings.TrimPrefix(public.Images[0].URL, "/api/v1")
	codePath := "/whispers/posts/" + post.ID + "/share-code?env_version=trial"
	request("GET", codePath, "", nil, nil, 401)
	var issued whisper.ShareCode
	for _, state := range []string{"unverified", "pending", "rejected", "verified"} {
		must(root.Model(&entity.Account{}).Where("id=?", otherActor).Update("verification", state).Error)
		request("GET", codePath, otherToken, nil, &issued, 200)
	}
	if len(issued.Image) == 0 || issued.ContentVersion != public.ContentVersion ||
		codePage != "pages/whispers/detail" || codeScene != strings.ReplaceAll(post.ID, "-", "") || codeEnv != "trial" {
		t.Fatal("小程序码未绑定实际悄悄话与当前公开版本")
	}
	request("GET", "/me/whispers/posts/"+post.ID, token, nil, &post, 200)
	request("GET", oldImage+"?variant=thumbnail", "", nil, nil, 200)
	t.Run("单连接池并发读取公开缩略图", func(t *testing.T) {
		pool, err := app.runtime.database.DB()
		if err != nil {
			t.Fatal(err)
		}
		previousLimit := pool.Stats().MaxOpenConnections
		pool.SetMaxOpenConns(1)
		defer pool.SetMaxOpenConns(previousLimit)
		bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		results := make(chan int, 2)
		for range 2 {
			go func() {
				req := httptest.NewRequestWithContext(bounded, "GET", "/api/v1"+oldImage+"?variant=thumbnail", nil)
				res := httptest.NewRecorder()
				router.ServeHTTP(res, req)
				results <- res.Code
			}()
		}
		first, second := <-results, <-results
		if first != 200 || second != 200 {
			t.Fatalf("公开缩略图并发读取失败：%d、%d", first, second)
		}
	})
	request("PUT", "/me/whispers/posts/"+post.ID, token, whisper.PostInput{ContentInput: whisper.ContentInput{Body: "本地重审新版", Identity: whisper.IdentityInput{Mode: "anonymous"}}, ExpectedVersion: post.Version}, &post, 200)
	if len(post.Images) != 1 || post.Images[0].ID != uploaded.ID {
		t.Fatal("旧客户端编辑丢失图片")
	}
	request("GET", oldImage, "", nil, nil, 404)
	request("GET", "/whispers/posts/"+post.ID, "", nil, nil, 404)
	if _, exists := listed("/whispers/posts", ""); exists {
		t.Fatal("待审改稿仍出现在公开列表")
	}
	request("GET", codePath, otherToken, nil, nil, 404)
	request("POST", "/me/whispers/posts/"+post.ID+"/submit", token, map[string]int64{"expected_version": post.Version}, &post, 202)
	approve("whisper_post", post.ID)
	request("GET", "/whispers/posts/"+post.ID, "", nil, &public, 200)
	if public.Body != "本地重审新版" || len(public.Images) != 1 || public.Images[0].URL == "/api/v1"+oldImage {
		t.Fatal("旧分享未回到新版或图片URL未更新")
	}
	request("GET", oldImage, "", nil, nil, 404)
	newImage := strings.TrimPrefix(public.Images[0].URL, "/api/v1")
	request("GET", newImage, "", nil, nil, 200)
	if item, exists := listed("/whispers/posts", otherToken); !exists || !slices.Equal(item.Images, public.Images) {
		t.Fatal("重审后列表未切换到新版图片")
	}
	request("GET", "/me/whispers/posts/"+post.ID, token, nil, &post, 200)
	request("POST", "/me/whispers/posts/"+post.ID+"/withdraw", token, map[string]int64{"expected_version": post.Version}, &post, 200)
	request("GET", "/whispers/posts/"+post.ID, "", nil, nil, 404)
	request("GET", newImage, "", nil, nil, 404)
	if _, exists := listed("/whispers/posts", otherToken); exists {
		t.Fatal("撤回的帖子仍出现在公开列表")
	}
	request("PUT", "/me/whispers/posts/"+post.ID, token, whisper.PostInput{ContentInput: whisper.ContentInput{Body: "本地移除图片", Identity: whisper.IdentityInput{Mode: "anonymous"}, ImageIDs: []string{}}, ExpectedVersion: post.Version}, &post, 200)
	if len(post.Images) != 0 {
		t.Fatal("新客户端明确清空失败")
	}
	request("GET", newImage, "", nil, nil, 404)
	second := uploadImage(token, uuid.NewString(), "image/png", validImage, 200)
	third := uploadImage(token, uuid.NewString(), "image/png", validImage, 200)
	fourth := uploadImage(token, uuid.NewString(), "image/png", validImage, 200)
	edit := whisper.PostInput{ContentInput: whisper.ContentInput{Body: "合成图审核测试", Identity: whisper.IdentityInput{Mode: "anonymous"}, ImageIDs: []string{uploaded.ID, second.ID, third.ID, fourth.ID}}, ExpectedVersion: post.Version}
	request("PUT", "/me/whispers/posts/"+post.ID, token, edit, nil, 400)
	edit.ImageIDs = []string{third.ID, uploaded.ID, second.ID}
	request("PUT", "/me/whispers/posts/"+post.ID, token, edit, &post, 200)
	if len(post.Images) != 3 || post.Images[0].ID != third.ID || post.Images[2].ID != second.ID {
		t.Fatal("三张图片未按保存顺序回显")
	}
	must(whisper.RecordImageReview(ctx, root, actor, third.ID, "approved"))
	must(whisper.RecordImageReview(ctx, root, actor, second.ID, "rejected"))
	request("POST", "/me/whispers/posts/"+post.ID+"/submit", token, map[string]int64{"expected_version": post.Version}, &post, 202)
	wait(func() bool {
		var record entity.WhisperPost
		return root.Where("id=?", post.ID).Take(&record).Error == nil && record.ReviewState == "rejected"
	})
	request("GET", "/whispers/posts/"+post.ID, "", nil, nil, 404)
	must(whisper.RecordImageReview(ctx, root, actor, fourth.ID, "approved"))
	request("GET", "/me/whispers/posts/"+post.ID, token, nil, &post, 200)
	edit.ExpectedVersion = post.Version
	edit.ImageIDs = []string{third.ID, uploaded.ID, fourth.ID}
	request("PUT", "/me/whispers/posts/"+post.ID, token, edit, &post, 200)
	request("POST", "/me/whispers/posts/"+post.ID+"/submit", token, map[string]int64{"expected_version": post.Version}, &post, 202)
	approve("whisper_post", post.ID)
	if item, exists := listed("/whispers/posts?limit=1", otherToken); !exists || len(item.Images) != 3 {
		t.Fatal("三图帖未在列表显示当前版本的全部图片")
	} else {
		for position, id := range edit.ImageIDs {
			if item.Images[position].ID != id || item.Images[position].Position != int16(position) {
				t.Fatal("公开列表图片顺序与发布顺序不同")
			}
		}
	}
	var capsule whisper.Capsule
	request(
		"POST",
		"/me/whispers/capsules",
		token,
		whisper.CapsuleInput{
			Body:                 "本人胶囊原文",
			UnlockAt:             time.Now().UTC().Truncate(time.Second).Add(time.Hour),
			SafetyNoticeAccepted: true,
		},
		&capsule,
		202,
	)
	request("GET", "/me/whispers/capsules/"+capsule.ID, token, nil, &capsule, 200)
	if capsule.Body != nil {
		t.Fatal("提前泄漏胶囊")
	}
	approve("whisper_capsule", capsule.ID)
	must(root.Exec("UPDATE whisper_capsules SET created_at=clock_timestamp()-interval '2 minutes',unlock_at=date_trunc('second',clock_timestamp())-interval '1 second' WHERE id=?", capsule.ID).
		Error)
	request("GET", "/me/whispers/capsules/"+capsule.ID, token, nil, &capsule, 200)
	if capsule.Body == nil || *capsule.Body != "本人胶囊原文" {
		t.Fatal("到期胶囊读取失败")
	}
	var account entity.Account
	must(root.Where("id=?", actor).Take(&account).Error)
	request(
		"POST",
		"/me/deletion-requests",
		token,
		privacy.DeletionInput{Confirmation: "delete_account", ExpectedVersion: account.Version},
		nil,
		202,
	)
	request("GET", "/me", token, nil, nil, 401)
	if e = app.Ready(ctx); e != nil {
		t.Fatal("已装配API基础检查失败", e)
	}
	// 文件日志保持目标屏障，恢复清理完成后才能新开读取进程。
	_, e = OpenWhispers(ctx, cfg, client, log)
	if e == nil {
		t.Fatal("本地日志恢复门禁被绕过")
	}
	cancel()
	must(<-done)
	stopped = true
	// 上传由开发 API 使用隔离目录完成，恢复必须使用同一存储与密钥。
	must(RunPrivacyWorker(ctx, "integration", dc, "account", log, false, true))
	entries, e := os.ReadDir(objects)
	must(e)
	if len(entries) != 0 {
		t.Fatal("本人私有图片在注销清理后仍有残留")
	}
	rebuilt, e := OpenWhispers(ctx, cfg, client, log)
	must(e)
	t.Run("独立悄悄话服务装配公开配置与微信取码", func(t *testing.T) {
		testWhisperShareRoutes(t, rebuilt)
	})
	must(rebuilt.Close())
	t.Run("分享仅要求公开资格与有效会话", func(t *testing.T) {
		testShareAccess(t, root, router, publicContent, otherActor, otherToken)
	})
	if bin := testconfig.Value("whisper_server_binary"); bin != "" {
		yaml := filepath.Join(dir, "server.yaml")
		must(os.WriteFile(yaml, []byte("environment: development\n"), 0600))
		cmd := exec.Command(bin, "-config", yaml, "-check")
		cmd.Env = []string{}
		for _, v := range os.Environ() {
			if !strings.HasPrefix(v, "APP_") {
				cmd.Env = append(cmd.Env, v)
			}
		}
		raw, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("本地实际server诊断失败: %s", raw)
		}
	}
	t.Log("单DSN组合API、真实PG/Redis、岗位隔离、原文人工审核、本人胶囊及本地删除重启门禁通过；身份为合成fixture")
}

type whisperCodeFixture func(context.Context, string, string, string) ([]byte, error)

func (f whisperCodeFixture) MiniappCode(ctx context.Context, page, scene, env string) ([]byte, error) {
	return f(ctx, page, scene, env)
}
