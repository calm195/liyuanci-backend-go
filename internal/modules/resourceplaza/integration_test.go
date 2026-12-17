package resourceplaza_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/migration"
	"github.com/calm195/liyuanci-backend-go/internal/modules/privacy"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
	"github.com/calm195/liyuanci-backend-go/internal/modules/safety"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

type testKeys struct{}

func (testKeys) Wrap(_ context.Context, b []byte) (string, []byte, error) {
	return "synthetic", append([]byte(nil), b...), nil
}

func (testKeys) Unwrap(_ context.Context, _ string, b []byte) ([]byte, error) {
	return append([]byte(nil), b...), nil
}

// TestPostgresHTTP 使用独立临时数据库及真实受限PG身份、HTTP；KMS和账号是明确合成夹具。
func TestPostgresHTTP(t *testing.T) {
	runResourceHTTP(t, false, false)
}

// runResourceHTTP 为资料与学习链路提供独立数据库、两种受限数据库角色及真实 HTTP 会话。
func runResourceHTTP(t *testing.T, learning, comments bool) {
	dsn := testconfig.Value("resource_test_dsn")
	if dsn == "" {
		t.Skip("需显式隔离PostgreSQL管理员DSN")
	}
	ctx, log := context.Background(), zap.NewNop()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	open := func(v string) *gorm.DB {
		t.Helper()
		db, e := gorm.Open(postgres.New(postgres.Config{DSN: v, PreferSimpleProtocol: true}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		must(e)
		p, e := db.DB()
		must(e)
		t.Cleanup(func() { _ = p.Close() })
		return db
	}
	parent := open(dsn)
	var base string
	must(parent.Raw("SELECT current_database()").Scan(&base).Error)
	if base != "postgres" && base != "liyuanci" && base != "whisper_test" {
		t.Fatal("拒绝非测试父库")
	}
	name := "resource_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	must(parent.Exec("CREATE DATABASE " + name).Error)
	t.Cleanup(func() {
		if e := parent.Exec("DROP DATABASE " + name).Error; e != nil {
			t.Error(e)
		}
	})
	dbdsn := strings.Replace(dsn, "dbname="+base+" ", "dbname="+name+" ", 1)
	if dbdsn == dsn {
		t.Fatal("需要显式dbname参数及后续空格")
	}
	root := open(dbdsn)
	must(migration.Run(ctx, root, log, "up"))
	must(testconfig.ApplyDatabaseRoles(ctx, root, log))
	api, adminDB := open(dbdsn+" options='-c role=liyuanci_api'"), open(dbdsn+" options='-c role=liyuanci_admin_api'")
	var missingComments int64
	must(root.Raw(`SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace JOIN pg_attribute a ON a.attrelid=c.oid WHERE n.nspname='public' AND c.relname IN ('resource_categories','resource_materials','resource_feedback','resource_audits') AND a.attnum>0 AND NOT a.attisdropped AND nullif(btrim(col_description(c.oid,a.attnum)),'') IS NULL`).
		Scan(&missingComments).
		Error)
	if missingComments != 0 {
		t.Fatal("新表字段缺中文注释")
	}
	for _, v := range []struct {
		db  *gorm.DB
		sql string
	}{
		{api, "UPDATE public.resource_materials SET title='禁止' WHERE false"},
		{adminDB, "DELETE FROM public.resource_materials WHERE false"},
		{
			open(dbdsn + " options='-c role=liyuanci_crisis_api'"),
			"SELECT * FROM public.resource_materials LIMIT 0",
		},
	} {
		if e := v.db.Exec(v.sql).Error; e == nil {
			t.Fatal("越权数据库操作放行")
		}
	}
	codec, e := securedata.New(testKeys{}, log)
	must(e)
	qrObjects := &submissionQRObjectsFixture{Objects: local.Objects{Root: t.TempDir(), Logger: log}}
	cfg := resourceplaza.Config{
		Command:             command.Config{Timeout: 10 * time.Second, LockTimeout: time.Second, ReceiptTTL: time.Hour, MaxAttempts: 3},
		Key:                 bytes.Repeat([]byte{71}, 32),
		Objects:             resourceObjectsFixture{},
		SubmissionQRObjects: qrObjects,
	}
	var expiredVisit atomic.Bool
	if learning {
		cfg.CheckLearningText = func(_ context.Context, _ *gorm.DB, _ string, text string) error {
			if expiredVisit.Load() {
				return command.ErrWeChatVisitExpired
			}
			switch text {
			case "隔离文本拦截样例":
				return command.ErrContentViolation
			case "隔离微信复核课程", "隔离过窗前需人工复核", "提交人工复核的授课体验", "提交人工复核的课程短评":
				return command.ErrContentReview
			case "隔离本地风险课程":
				return command.ErrReviewPending
			case "隔离检测依赖不可用":
				return command.ErrUnavailable
			}
			return nil
		}
		cfg.CheckCommentText = cfg.CheckLearningText
		cfg.CheckLearningRules = func(_ context.Context, _ *gorm.DB, text string) error {
			if expiredVisit.Load() && text == "隔离审核时词库变更" {
				return command.ErrReviewPending
			}
			return nil
		}
	}
	// 评论用合作项目当前运行时的共用数据库模式，同时保留旧隔离角色回归。
	if comments {
		api, adminDB = root, root
	}
	student, e := resourceplaza.New(api, log, codec, cfg)
	must(e)
	admin, e := resourceplaza.New(adminDB, log, codec, cfg)
	must(e)
	r := httpapi.New(log, func(context.Context) error { return nil })
	must(httpapi.RegisterResources(r, student, admin))
	httpapi.RegisterCommentHistory(r, student, nil)
	if comments {
		s, err := safety.New(root, log, codec, safety.Config{
			Command: cfg.Command, Key: bytes.Repeat([]byte{93}, 32), MaxTextBytes: 2000,
		})
		must(err)
		must(httpapi.RegisterSafety(r, s, s))
	}
	server := httptest.NewServer(r)
	t.Cleanup(server.Close)
	session := func(id string, isAdmin bool) string {
		tok := uuid.NewString()
		h := sha256.Sum256([]byte(tok))
		s := entity.Session{ID: uuid.NewString(), TokenHash: h[:], AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}
		if isAdmin {
			s.AdminID = &id
		} else {
			s.AccountID = &id
		}
		must(root.Create(&s).Error)
		return tok
	}
	makeAdmin := func(role string) (string, string) {
		id, ref := uuid.NewString(), uuid.NewString()
		must(root.Create(&entity.AdminAccount{ID: id, CredentialRef: &ref}).Error)
		must(root.Create(&entity.AdminRoleBinding{AdminID: id, Role: role}).Error)
		return id, session(id, true)
	}
	makeStudent := func(verification string) (string, string) {
		id := uuid.NewString()
		must(root.Create(&entity.Account{ID: id, Nickname: "隔离测试学生", Verification: verification}).Error)
		return id, session(id, false)
	}
	aid, at := makeAdmin("review_operator")
	_, st := makeAdmin("super_admin")
	_, ct := makeAdmin("crisis_operator")
	uid, ut := makeStudent("verified")
	_, nt := makeStudent("unverified")
	captures := []map[string]any{}
	defer func() {
		if path := testconfig.Value("resource_http_capture"); path != "" && !learning && !t.Failed() {
			b, e := json.MarshalIndent(captures, "", "  ")
			must(e)
			must(os.WriteFile(path, b, 0600))
		}
	}()

	request := func(version, method, path, token, key string, body any, want int) resourceResponse {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, e = json.Marshal(body)
			must(e)
		}
		req, e := http.NewRequest(method, server.URL+"/api/v1"+path, bytes.NewReader(raw))
		must(e)
		req.Header.Set("Authorization", "Bearer "+token)
		if version != "" {
			req.Header.Set("X-Learning-Version", version)
		}
		if method != "GET" {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", key)
		}
		res, e := server.Client().Do(req)
		must(e)
		defer res.Body.Close()
		b, e := io.ReadAll(res.Body)
		must(e)
		var out resourceResponse
		must(json.Unmarshal(b, &out))
		captures = append(captures, map[string]any{"method": method, "path": path, "status": res.StatusCode, "body": json.RawMessage(b)})
		if res.StatusCode != want {
			t.Fatalf("%s %s got %d: %s", method, path, res.StatusCode, b)
		}
		if res.Header.Get("Cache-Control") != "no-store" {
			t.Fatal("缺no-store")
		}
		if version == "2.2" && res.Header.Get("X-Learning-Version") != version {
			t.Fatal("学分协议缺少回显")
		}
		if want >= 400 && out.Data != nil {
			t.Fatal("错误泄露data")
		}
		return out
	}
	call := func(method, path, token, key string, body any, want int) resourceResponse {
		t.Helper()
		return request("", method, path, token, key, body, want)
	}
	if comments {
		secondID, other := makeStudent("verified")
		exerciseOfferingComments(t, call, root, at, ut, session(uid, false), other, nt, ct, aid, secondID, student)
		return
	}
	if learning {
		credits := func(method, path, token, key string, body any, want int) resourceResponse {
			t.Helper()
			return request("2.2", method, path, token, key, body, want)
		}
		_, second := makeStudent("verified")
		exerciseLearningHTTP(t, call, root, at, ut, second, nt, ct)
		newID, newStudent := makeStudent("verified")
		exerciseApplicationNameChecks(t, call, root, codec, expiredVisit.Store, at, newStudent)
		exerciseApplicationBoundaries(t, call, root, server.URL, at, st, newStudent, newID)
		_, applicant := makeStudent("verified")
		_, reader := makeStudent("verified")
		exerciseCourseCredits(t, credits, call, root, at, applicant, reader)
		return
	}
	t.Run("资料投稿二维码", func(t *testing.T) {
		exerciseSubmissionQR(t, server, root, admin, qrObjects, at, st, ct, ut)
	})
	_ = call("GET", "/resources", nt, "", nil, 403)
	_ = call("GET", "/admin/resources", ut, "", nil, 403)
	_ = call("GET", "/resources", at, "", nil, 403)
	_ = call("GET", "/admin/resources/"+uuid.NewString(), ct, "", nil, 403)
	cat := call("POST", "/admin/resource-categories", at, "cat1", map[string]any{"name": "  数学  ", "sort_order": 1}, 201).Data
	cid := cat["id"].(string)
	call("POST", "/admin/resource-categories", at, "cat2", map[string]any{"name": "数学"}, 409)
	call("GET", "/resource-categories", ut, "", nil, 200)
	call("GET", "/admin/resource-categories", at, "", nil, 200)
	call("GET", "/admin/resource-categories/"+cid, at, "", nil, 200)
	cat = call(
		"PUT",
		"/admin/resource-categories/"+cid,
		at,
		"cat-edit",
		map[string]any{"name": "数学", "sort_order": 2, "enabled": true, "expected_version": 1},
		200,
	).Data
	// 文件上传使用合成对象网关，数据库预约、权限、绑定与替换均走真实事务。
	file, uploadErr := admin.UploadFile(ctx, at, "file-one", "", "课程.pdf", strings.NewReader("%PDF-1.4\n合成资料"))
	must(uploadErr)
	again, uploadErr := admin.UploadFile(ctx, at, "file-one", "", "课程.pdf", strings.NewReader("%PDF-1.4\n合成资料"))
	must(uploadErr)
	if again.ID != file.ID {
		t.Fatal("文件重试创建了重复对象")
	}
	_, uploadErr = admin.UploadFile(ctx, at, "file-one", "", "课程.pdf", strings.NewReader("%PDF-1.4\n不同内容"))
	if uploadErr != command.ErrIdempotencyConflict {
		t.Fatal("文件幂等冲突未拒绝", uploadErr)
	}
	_, uploadErr = admin.UploadFile(ctx, ct, "denied", "", "课程.pdf", strings.NewReader("%PDF-1.4\n资料"))
	if uploadErr != command.ErrForbidden {
		t.Fatal("越权文件上传未拒绝", uploadErr)
	}
	fileMaterial := call("POST", "/admin/resources", at, "file-material", map[string]any{"title": "文件资料", "category_id": cid, "file_id": file.ID}, 201).Data
	fid := fileMaterial["id"].(string)
	if fileMaterial["file"].(map[string]any)["id"] != file.ID {
		t.Fatal("文件元信息未返回")
	}
	call("POST", "/admin/resources/"+fid+"/publish", at, "file-publish", map[string]any{"expected_version": 1}, 200)
	fileDownload := call("GET", "/resources/"+fid+"/download-info?expected_version=2", ut, "", nil, 200).Data
	if fileDownload["file"].(map[string]any)["name"] != "课程.pdf" || !strings.Contains(fileDownload["download_url"].(string), "signed.test") {
		t.Fatal("未返回签名文件下载")
	}
	call("POST", "/admin/resources/"+fid+"/offline", at, "file-offline", map[string]any{"expected_version": 2, "reason": "替换文件"}, 200)
	nextFile, uploadErr := admin.UploadFile(ctx, at, "file-two", "", "新版.pdf", strings.NewReader("%PDF-1.4\n新版资料"))
	must(uploadErr)
	replaced := call("PUT", "/admin/resources/"+fid+"/content", at, "file-replace", map[string]any{"title": "文件资料", "category_id": cid, "description": "", "file_id": nextFile.ID, "expected_version": 3}, 200).Data
	if replaced["file"].(map[string]any)["id"] != nextFile.ID {
		t.Fatal("文件未原子替换")
	}

	// 清理器失败后重试旧文件，当前仍引用的文件不得删除。
	must(root.Model(&entity.ResourceFile{}).Where("id IN ?", []string{file.ID, nextFile.ID}).Update("removable_after", time.Now().Add(-time.Hour)).Error)
	journalDirectory := t.TempDir()
	must(os.Chmod(journalDirectory, 0700))
	journal, journalErr := privacy.NewFileJournal(filepath.Join(journalDirectory, "cleanup.journal"), codec, log)
	must(journalErr)
	cleanupObjects := &resourceCleanupFixture{}
	cleanupDB := open(dbdsn + " options='-c role=liyuanci_privacy_maintenance'")
	cleaner, cleanerErr := privacy.New(cleanupDB, journal, codec, log, privacy.Config{Command: cfg.Command, Key: bytes.Repeat([]byte{72}, 32), ReceiptTTL: time.Hour, RetryDelay: time.Millisecond, ResourceObjects: cleanupObjects})
	must(cleanerErr)
	cleanupContext, stopCleanup := context.WithCancel(ctx)
	cleanupDone := make(chan error, 1)
	go func() { cleanupDone <- cleaner.Run(cleanupContext, "account", time.Millisecond) }()
	deadline := time.Now().Add(5 * time.Second)
	removed := int64(0)
	for time.Now().Before(deadline) {
		must(root.Model(&entity.ResourceFile{}).Where("id=? AND removed_at IS NOT NULL", file.ID).Count(&removed).Error)
		if removed == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	stopCleanup()
	must(<-cleanupDone)
	if removed != 1 || cleanupObjects.calls.Load() != 2 {
		t.Fatal("旧文件清理未重试成功", removed, cleanupObjects.calls.Load())
	}
	var liveFile entity.ResourceFile
	must(root.Where("id=?", nextFile.ID).Take(&liveFile).Error)
	if liveFile.RemovedAt != nil || liveFile.CleanupStartedAt != nil {
		t.Fatal("当前文件被清理")
	}
	_, uploadErr = admin.UploadFile(ctx, at, "file-one", "", "课程.pdf", strings.NewReader("%PDF-1.4\n合成资料"))
	if uploadErr != command.ErrConflict {
		t.Fatal("清理后的旧预约允许重启上传", uploadErr)
	}
	input := map[string]any{
		"title":           " ABC资料 ",
		"category_id":     cid,
		"description":     "学期\r\n完整资料",
		"download_url":    "https://example.test/a?x=%2F",
		"extraction_code": "aB12",
	}
	assertInteractionFields := func(data map[string]any, student bool) {
		t.Helper()
		for _, name := range []string{"view_count", "favorited"} {
			_, present := data[name]
			if present != student {
				t.Fatalf("互动字段投影边界错误：field=%s student=%v present=%v", name, student, present)
			}
		}
	}
	res := call("POST", "/admin/resources", at, "r1", input, 201).Data
	assertInteractionFields(res, false)
	id := res["id"].(string)
	if res["title"] != "ABC资料" {
		t.Fatal("归一化失效")
	}
	call("GET", "/resources/"+id, ut, "", nil, 404)
	adminList := call("GET", "/admin/resources", at, "", nil, 200).Data
	for _, item := range adminList["items"].([]any) {
		assertInteractionFields(item.(map[string]any), false)
	}
	assertInteractionFields(call("GET", "/admin/resources/"+id, at, "", nil, 200).Data, false)
	call("POST", "/admin/resources/"+id+"/publish", at, "pub1", map[string]any{"expected_version": 1}, 200)
	var initial entity.ResourceMaterial
	must(root.Take(&initial, "id=?", id).Error)
	if initial.FirstPublishedAt == nil || initial.PublishedAt == nil || !initial.FirstPublishedAt.Equal(*initial.PublishedAt) {
		t.Fatal("首次上架时刻不符")
	}
	replay := call("POST", "/admin/resources", at, "r1", input, 201).Data
	assertInteractionFields(replay, false)
	if replay["id"] != id || replay["status"] != "published" {
		t.Fatal("创建重放应返回当前状态")
	}
	studentList := call("GET", "/resources?q=abc", ut, "", nil, 200).Data
	for _, item := range studentList["items"].([]any) {
		assertInteractionFields(item.(map[string]any), true)
	}
	assertInteractionFields(call("GET", "/resources/"+id, ut, "", nil, 200).Data, true)
	download := call("GET", "/resources/"+id+"/download-info?expected_version=2", ut, "", nil, 200).Data
	if download["copy_text"] != "https://example.test/a?x=%2F\n提取码：aB12" {
		t.Fatal("复制协议错误")
	}
	call("GET", "/resources/"+id+"/download-info?expected_version=1", ut, "", nil, 409)
	// 禁言仍可读与复制，封禁先于未认证提示；已保存反馈不会被处罚追溯删除。
	penalty := func(kind string) string {
		pid := uuid.NewString()
		starts := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
		level := "general"
		var until *time.Time
		if kind == "mute" {
			x := starts.Add(168 * time.Hour)
			until = &x
		} else {
			level = "severe"
		}
		must(root.Create(&entity.Penalty{
			ID:             pid,
			AccountID:      uid,
			Level:          level,
			ActionKind:     kind,
			ViolationRef:   uuid.NewString(),
			ContentVersion: 1,
			StartsAt:       starts,
			EndsAt:         until,
			ReasonRef:      uuid.NewString(),
			SourceKind:     "direct",
		}).Error)
		return pid
	}
	mute := penalty("mute")
	call("GET", "/resources/"+id, ut, "", nil, 200)
	call("GET", "/resources/"+id+"/download-info?expected_version=2", ut, "", nil, 200)
	call(
		"PUT",
		"/resources/"+id+"/feedback",
		ut,
		"muted",
		map[string]any{"kind": "valid", "expected_content_version": 1, "expected_feedback_version": 0},
		403,
	)
	must(root.Delete(&entity.Penalty{}, "id=?", mute).Error)
	ban := penalty("ban")
	must(root.Model(&entity.Account{}).Where("id=?", uid).Update("verification", "unverified").Error)
	if got := call("GET", "/resources", ut, "", nil, 403); got.Error != "FORBIDDEN" {
		t.Fatal("封禁优先级错误")
	}
	must(root.Delete(&entity.Penalty{}, "id=?", ban).Error)
	must(root.Model(&entity.Account{}).Where("id=?", uid).Update("verification", "verified").Error)
	must(root.Delete(&entity.AdminRoleBinding{}, "admin_id=?", aid).Error)
	call("GET", "/admin/resources", at, "", nil, 403)
	must(root.Create(&entity.AdminRoleBinding{AdminID: aid, Role: "review_operator"}).Error)
	must(root.Model(&entity.AdminAccount{}).Where("id=?", aid).Update("auth_epoch", 2).Error)
	call("GET", "/admin/resources", at, "", nil, 401)
	must(root.Model(&entity.AdminAccount{}).Where("id=?", aid).Update("auth_epoch", 1).Error)
	fb := map[string]any{"kind": "valid", "expected_content_version": 1, "expected_feedback_version": 0}
	feedbackPath := "/resources/" + id + "/feedback"
	_, peer := makeStudent("verified")
	call("PUT", feedbackPath, ut, "missing-kind", map[string]any{"expected_content_version": 1, "expected_feedback_version": 0}, 400)
	emptyFeedback := map[string]any{"kind": nil, "expected_content_version": 1, "expected_feedback_version": 0}
	for range 2 {
		out := call("PUT", feedbackPath, ut, "first-empty", emptyFeedback, 200).Data
		if out["my_feedback"] != nil || out["my_feedback_version"] != float64(0) ||
			out["feedback_summary"].(map[string]any)["total"] != float64(0) {
			t.Fatal("首次空反馈应保持版本为零", out)
		}
	}
	var emptyCount int64
	must(root.Model(&entity.ResourceFeedback{}).Where("resource_id=? AND account_id=?", id, uid).Count(&emptyCount).Error)
	if emptyCount != 0 {
		t.Fatal("首次空反馈不得插入空投票记录")
	}
	if r := call("PUT", feedbackPath, ut, "first-empty", fb, 409); r.Error != "IDEMPOTENCY_CONFLICT" {
		t.Fatal("首次空反馈仍必须锁住同一幂等键", r)
	}
	call("PUT", feedbackPath, ut, "f1", fb, 200)
	if out := call("PUT", feedbackPath, ut, "first-empty", emptyFeedback, 200).Data; out["my_feedback_version"] != float64(1) ||
		out["my_feedback"].(map[string]any)["kind"] != "valid" {
		t.Fatal("空反馈回执重放应读到本内容版本的当前有效选择", out)
	}
	fb2 := map[string]any{"kind": "outdated", "expected_content_version": 1, "expected_feedback_version": 1}
	call("PUT", feedbackPath, ut, "f2", fb2, 200)
	f := call("PUT", feedbackPath, ut, "f1", fb, 200).Data
	if f["my_feedback"].(map[string]any)["kind"] != "outdated" || f["my_feedback_version"] != float64(2) {
		t.Fatal("反馈重放恢复旧选项")
	}
	call("PUT", feedbackPath, ut, "f3", fb, 409)
	res = call("GET", "/admin/resources/"+id, at, "", nil, 200).Data
	if res["version"] != float64(2) || res["feedback_summary"].(map[string]any)["outdated"] != float64(1) {
		t.Fatal("反馈污染资源版本或汇总")
	}
	call("PUT", feedbackPath, peer, "peer-feedback", fb, 200)
	cancelFeedback := map[string]any{"kind": nil, "expected_content_version": 1, "expected_feedback_version": 2}
	assertCanceled := func(out map[string]any) {
		t.Helper()
		summary := out["feedback_summary"].(map[string]any)
		if out["my_feedback"] != nil || out["my_feedback_version"] != float64(3) ||
			summary["valid"] != float64(1) || summary["outdated"] != float64(0) || summary["total"] != float64(1) {
			t.Fatalf("取消、重放或详情读取污染反馈版本与计数：%+v", out)
		}
	}
	assertCanceled(call("PUT", feedbackPath, ut, "cancel-feedback", cancelFeedback, 200).Data)
	assertCanceled(call("PUT", feedbackPath, ut, "cancel-feedback", cancelFeedback, 200).Data)
	assertCanceled(call("PUT", feedbackPath, ut, "f2", fb2, 200).Data)
	assertCanceled(call("GET", "/resources/"+id, ut, "", nil, 200).Data)
	call("PUT", feedbackPath, ut, "stale-feedback", fb2, 409)
	call(
		"PUT",
		"/admin/resource-categories/"+cid,
		at,
		"disable",
		map[string]any{"name": "数学", "sort_order": 2, "enabled": false, "expected_version": cat["version"]},
		409,
	)
	call(
		"POST",
		"/admin/resources/"+id+"/offline",
		at,
		"off1",
		map[string]any{"expected_version": 2, "reason": "更新资料"},
		200,
	)
	update := map[string]any{
		"title":            "ABC资料",
		"category_id":      cid,
		"description":      "学期\n完整资料",
		"download_url":     "https://example.test/a?x=%2F",
		"extraction_code":  "aB12",
		"expected_version": 3,
	}
	res = call("PUT", "/admin/resources/"+id+"/content", at, "noop", update, 200).Data
	if res["version"] != float64(3) || res["feedback_summary"].(map[string]any)["total"] != float64(1) {
		t.Fatal("无变化保存清票")
	}
	update["title"] = "新版资料"
	res = call("PUT", "/admin/resources/"+id+"/content", at, "update", update, 200).Data
	if res["content_version"] != float64(2) || res["feedback_summary"].(map[string]any)["total"] != float64(0) {
		t.Fatal("换版未清票")
	}
	var n int64
	must(root.Model(&entity.CommandReceipt{}).Where("actor_id=?", uid).Count(&n).Error)
	if n != 0 {
		t.Fatal("旧反馈回执未删除")
	}
	call("POST", "/admin/resources/"+id+"/publish", at, "pub2", map[string]any{"expected_version": 4}, 200)
	var republished entity.ResourceMaterial
	must(root.Take(&republished, "id=?", id).Error)
	if republished.FirstPublishedAt == nil || !republished.FirstPublishedAt.Equal(*initial.FirstPublishedAt) {
		t.Fatal("再次上架改写了首次时间")
	}
	if r := call("PUT", feedbackPath, ut, "first-empty", emptyFeedback, 409); r.Error != "VERSION_CONFLICT" {
		t.Fatal("旧内容版本的空反馈回执应拒绝重放", r)
	}
	emptyFeedback["expected_content_version"] = 2
	if out := call("PUT", feedbackPath, ut, "first-empty", emptyFeedback, 200).Data; out["my_feedback_version"] != float64(0) ||
		out["my_feedback"] != nil || out["content_version"] != float64(2) {
		t.Fatal("内容换版后的首次空反馈必须从版本 0 开始", out)
	}
	call("GET", "/resources/"+id+"/download-info?expected_version=2", ut, "", nil, 409)
	must(admin.SetBarrier(ctx, st, "barrier", "barrier1", id, false, true))
	call("GET", "/resources/"+id, ut, "", nil, 404)
	res = call("GET", "/admin/resources/"+id, at, "", nil, 200).Data
	if res["status"] != "offline" || res["visibility_blocked"] != true {
		t.Fatal("屏障未下架")
	}
	must(admin.SetBarrier(ctx, st, "barrier", "barrier2", id, true, true))
	call("GET", "/admin/resources/"+id, at, "", nil, 404)
	call("POST", "/admin/resources", at, "r1", input, 404)
	// 分页和主体/筛选绑定，静态结果不重不漏；不同管理员的分类引用竞争。
	for i := 0; i < 3; i++ {
		v := call(
			"POST",
			"/admin/resources",
			at,
			uuid.NewString(),
			map[string]any{"title": "分页资料", "category_id": cid, "download_url": "https://example.test/page"},
			201,
		).Data
		call(
			"POST",
			"/admin/resources/"+v["id"].(string)+"/publish",
			at,
			uuid.NewString(),
			map[string]any{"expected_version": 1},
			200,
		)
	}
	page := call("GET", "/resources?q=分页&limit=1", ut, "", nil, 200).Data
	seen := map[string]bool{}
	firstCursor := page["next_cursor"].(string)
	for {
		for _, item := range page["items"].([]any) {
			id := item.(map[string]any)["id"].(string)
			if seen[id] {
				t.Fatal("重复分页")
			}
			seen[id] = true
		}
		c := page["next_cursor"]
		if c == nil {
			break
		}
		page = call("GET", "/resources?q=分页&limit=1&cursor="+url.QueryEscape(c.(string)), ut, "", nil, 200).Data
	}
	if len(seen) != 3 {
		t.Fatal("分页遗漏")
	}
	_, otherToken := makeStudent("verified")
	for _, path := range []string{"/resources?q=分页&limit=2&cursor=", "/resources?q=其他&limit=1&cursor="} {
		call("GET", path+url.QueryEscape(firstCursor), ut, "", nil, 400)
	}
	call("GET", "/resources?q=分页&limit=1&cursor="+url.QueryEscape(firstCursor), otherToken, "", nil, 400)
	_, at2 := makeAdmin("review_operator")
	for i := 0; i < 5; i++ {
		v, e := admin.Write(
			ctx,
			at,
			"race",
			uuid.NewString(),
			"category_create",
			"",
			resourceplaza.Input{Name: uuid.NewString()[:20], Enabled: true},
		)
		must(e)
		cat := v.(map[string]any)
		raceID := cat["id"].(string)
		start := make(chan struct{})
		failures := make(chan error, 2)
		go func() {
			<-start
			_, e := admin.Write(
				ctx,
				at,
				"race",
				uuid.NewString(),
				"create",
				"",
				resourceplaza.Input{Title: "并发资料", CategoryID: raceID, DownloadURL: "https://example.test/race"},
			)
			failures <- e
		}()
		go func() {
			<-start
			_, e := admin.Write(
				ctx,
				at2,
				"race",
				uuid.NewString(),
				"category_update",
				raceID,
				resourceplaza.Input{Name: cat["name"].(string), Enabled: false, ExpectedVersion: 1},
			)
			failures <- e
		}()
		close(start)
		a, b := <-failures, <-failures
		if (a == nil) == (b == nil) {
			t.Fatalf("竞争应只成功一方: %v %v", a, b)
		}
		var invalid int64
		must(root.Raw("SELECT count(*) FROM public.resource_materials r JOIN public.resource_categories c ON c.id=r.category_id WHERE NOT c.enabled").
			Scan(&invalid).
			Error)
		if invalid != 0 {
			t.Fatal("产生停用分类引用")
		}
	}
	// 原始协议负例不能到达服务层或改变数据库。
	for _, raw := range []string{`{"name":"a","name":"b"}`, `{"name":"a","sort_order":1.0}`, `{"name":"\ud800"}`} {
		req, _ := http.NewRequest("POST", server.URL+"/api/v1/admin/resource-categories", strings.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+at)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", uuid.NewString())
		resp, e := server.Client().Do(req)
		must(e)
		_ = resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatal("协议负例放行", resp.StatusCode)
		}
	}
	// 相同主体并发同键创建只生成一个分类，反复返回同一当前对象。
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, e := admin.Write(
				ctx,
				at,
				"parallel",
				"parallel-key",
				"category_create",
				"",
				resourceplaza.Input{Name: "并发分类", Enabled: true},
			)
			errs <- e
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		must(e)
	}
	must(root.Model(&entity.ResourceCategory{}).Where("name=?", "并发分类").Count(&n).Error)
	if n != 1 {
		t.Fatal("并发幂等重复创建")
	}
	// 同一份课程资料在课程、开课与广场中共用 ID，查询与下载复核相同可见性。
	var courseCategory entity.ResourceCategory
	must(root.Where("is_course").Take(&courseCategory).Error)
	college := entity.LearningCollege{ID: uuid.NewString(), Name: "计算机学院", Enabled: true, Version: 1}
	teacher := entity.LearningTeacher{ID: uuid.NewString(), Name: "林澄", CollegeID: college.ID, Enabled: true, Version: 1}
	course := entity.LearningCourse{ID: uuid.NewString(), Name: "数据结构", Type: "professional_required", Enabled: true, Version: 1}
	otherCourse := entity.LearningCourse{ID: uuid.NewString(), Name: "离散数学", Type: "professional_required", Enabled: true, Version: 1}
	offering := entity.LearningOffering{ID: uuid.NewString(), CourseID: course.ID, TeacherID: teacher.ID, Enabled: true, Version: 1}
	for _, row := range []any{&college, &teacher, &course, &otherCourse, &offering} {
		must(root.Create(row).Error)
	}
	materialInput := map[string]any{
		"title": "课程联调期末卷林老师专属", "category_id": courseCategory.ID,
		"course_id": otherCourse.ID, "offering_id": offering.ID, "kind": "final_exam", "download_url": "https://example.test/final",
	}
	call("POST", "/admin/resources", at, "mismatched-offering", materialInput, 400)
	materialInput["course_id"] = course.ID
	bound := call("POST", "/admin/resources", at, "course-final", materialInput, 201).Data
	boundID := bound["id"].(string)
	if bound["teacher_name"] != teacher.Name || bound["college_name"] != college.Name || bound["course_name"] != course.Name {
		t.Fatalf("管理端缺课程关联信息：%+v", bound)
	}
	call("POST", "/admin/resources/"+boundID+"/publish", at, "course-final-publish", map[string]any{"expected_version": 1}, 200)
	materialInput["title"], materialInput["offering_id"], materialInput["kind"] = "课程联调通用期中卷", nil, "midterm_exam"
	common := call("POST", "/admin/resources", at, "course-midterm", materialInput, 201).Data
	commonID := common["id"].(string)
	call("POST", "/admin/resources/"+commonID+"/publish", at, "course-midterm-publish", map[string]any{"expected_version": 1}, 200)
	filtered := map[string]string{
		"course_id=" + course.ID + "&offering_id=" + offering.ID: boundID,
		"course_id=" + course.ID + "&kind=final_exam":            boundID,
		"q=" + url.QueryEscape("课程联调期末卷"):                        boundID,
		"course_id=" + course.ID + "&scope=common":               commonID,
		"course_id=" + course.ID + "&kind=midterm_exam":          commonID,
	}
	for filter, want := range filtered {
		rows := call("GET", "/resources?"+filter, ut, "", nil, 200).Data["items"].([]any)
		if len(rows) != 1 || rows[0].(map[string]any)["id"] != want {
			t.Fatalf("课程资料查询 %s 未返回同一资料：%+v", filter, rows)
		}
	}
	call("GET", "/resources?course_id="+otherCourse.ID+"&offering_id="+offering.ID, ut, "", nil, 400)
	call("POST", "/admin/resources/"+boundID+"/offline", at, "course-final-offline", map[string]any{"expected_version": 2, "reason": "测试回访"}, 200)
	for filter, want := range filtered {
		if want == boundID && len(call("GET", "/resources?"+filter, ut, "", nil, 200).Data["items"].([]any)) != 0 {
			t.Fatalf("下架后仍能在 %s 找到试卷", filter)
		}
	}
	call("GET", "/resources/"+boundID, ut, "", nil, 404)
	call("GET", "/resources/"+boundID+"/download-info?expected_version=2", ut, "", nil, 404)
	var categoryQueries atomic.Int64
	must(api.Callback().Query().After("gorm:query").Register("resource_test_category_count", func(tx *gorm.DB) {
		if strings.HasSuffix(tx.Statement.Table, "resource_categories") {
			categoryQueries.Add(1)
		}
	}))
	for _, limit := range []string{"1", "50"} {
		before := categoryQueries.Load()
		call("GET", "/resources?limit="+limit, ut, "", nil, 200)
		if categoryQueries.Load()-before != 1 {
			t.Fatal("列表分类查询数随行数增长")
		}
	}
	// 单机隔离连接的查询耗时仅作实现回归，不代表真实供应商或生产容量。
	for _, path := range []string{"/resources?limit=20", "/resources?q=分页&limit=20", "/resource-categories"} {
		samples := []time.Duration{}
		for i := 0; i < 100; i++ {
			start := time.Now()
			call("GET", path, ut, "", nil, 200)
			samples = append(samples, time.Since(start))
		}
		sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
		t.Logf("隔离串行查询 %s n=100 P95=%s", path, samples[94])
	}
	t.Run("批量导入", func(t *testing.T) {
		exerciseResourceImport(t, root, admin, at, st, ct)
	})
	t.Logf("真实PG/HTTP完成15操作、认证/权限、版本/幂等、反馈换版清理、分类引用、屏障与并发；独立库 %s", name)
}

// resourceObjectsFixture 明确模拟COS传输；不冒充真实供应商验证。
type resourceObjectsFixture struct{}

func (resourceObjectsFixture) PutResource(_ context.Context, _ string, data []byte, _ string) (string, error) {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("sha256:%x", sum), nil
}
func (resourceObjectsFixture) ResourceURL(_ context.Context, key, _ string) (string, error) {
	return "https://signed.test/" + key, nil
}

type resourceCleanupFixture struct{ calls atomic.Int64 }

func (f *resourceCleanupFixture) RemoveResource(context.Context, string) error {
	if f.calls.Add(1) == 1 {
		return command.ErrUnavailable
	}
	return nil
}
