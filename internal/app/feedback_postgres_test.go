package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/chat"
	"github.com/calm195/liyuanci-backend-go/internal/modules/feedback"
	"github.com/calm195/liyuanci-backend-go/internal/modules/privacy"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

// TestPostgresFeedback 覆盖普通登录提交、岗位、双人竞争与通知权限闭环。
func TestPostgresFeedback(t *testing.T) {
	dsn := testconfig.Value("whisper_text_test_dsn")
	if dsn == "" {
		t.Skip("需隔离 PostgreSQL，由 make integration 启用")
	}
	db, _, _ := applicationDatabase(t, dsn)
	log := zap.NewNop()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	codec, err := securedata.New(local.Keys{Key: bytes.Repeat([]byte{72}, 32), Logger: log}, log)
	must(err)
	cfg := command.Config{Timeout: 6 * time.Second, LockTimeout: 2 * time.Second, ReceiptTTL: time.Hour, MaxAttempts: 3}
	service, err := feedback.New(db, log, codec, cfg, bytes.Repeat([]byte{74}, 32))
	must(err)
	chatService, err := chat.New(db, log, codec, chat.Config{Command: cfg, Key: bytes.Repeat([]byte{77}, 32), MaxBodyBytes: 4096})
	must(err)
	router := httpapi.New(log, func(context.Context) error { return nil })
	must(httpapi.RegisterFeedback(router, service))
	must(httpapi.RegisterChat(router, chatService))
	httpapi.RegisterNotificationSummary(router, chatService.NotificationSummary)
	actor := func(role string) (string, string) {
		t.Helper()
		id, token := uuid.NewString(), uuid.NewString()
		hash := sha256.Sum256([]byte(token))
		session := entity.Session{ID: uuid.NewString(), TokenHash: hash[:], AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}
		if role == "" {
			must(db.Create(&entity.Account{ID: id, Nickname: "建议合成账号"}).Error)
			session.AccountID = &id
		} else {
			login := "fixture-" + id[:12]
			credential := "synthetic-feedback-" + id
			must(db.Create(&entity.AdminAccount{ID: id, LoginName: &login, CredentialRef: &credential}).Error)
			must(db.Create(&entity.AdminRoleBinding{AdminID: id, Role: role}).Error)
			session.AdminID = &id
		}
		must(db.Create(&session).Error)
		return id, token
	}
	ownerID, owner := actor("")
	_, other := actor("")
	_, operator := actor("review_operator")
	_, second := actor("review_operator")
	_, crisis := actor("crisis_operator")
	_, super := actor("super_admin")
	invoke := func(method, path, token, key string, body any) *httptest.ResponseRecorder {
		var input []byte
		if body != nil {
			input, _ = json.Marshal(body)
		}
		request := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(input))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		if key != "" {
			request.Header.Set("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, request)
		return w
	}
	check := func(w *httptest.ResponseRecorder, status int, into any) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("反馈响应 %d，应为 %d：%s", w.Code, status, w.Body.String())
		}
		if into != nil {
			var envelope struct{ Data json.RawMessage }
			must(json.Unmarshal(w.Body.Bytes(), &envelope))
			must(json.Unmarshal(envelope.Data, into))
		}
	}
	long := strings.Repeat("证", 500)
	check(invoke("POST", "/me/feedback", owner, "long", map[string]string{"body": long + "据"}), 400, nil)
	var created, replay feedback.Receipt
	check(invoke("POST", "/me/feedback", owner, "write", map[string]string{"body": "  " + long + "\n"}), 201, &created)
	check(invoke("POST", "/me/feedback", owner, "write", map[string]string{"body": long}), 201, &replay)
	if created.ID == "" || created != replay {
		t.Fatal("反馈重放未返回原回执")
	}
	check(invoke("POST", "/me/feedback", owner, "write", map[string]string{"body": "不同建议"}), 409, nil)
	check(invoke("GET", "/me/feedback/"+created.ID, other, "", nil), 404, nil)
	check(invoke("GET", "/admin/feedback", crisis, "", nil), 403, nil)
	check(invoke("GET", "/admin/feedback/"+created.ID, crisis, "", nil), 403, nil)
	check(invoke("GET", "/admin/feedback/"+created.ID, super, "", nil), 200, nil)
	var queue feedback.AdminPage
	check(invoke("GET", "/admin/feedback?status=pending&page=1&limit=20", operator, "", nil), 200, &queue)
	if queue.Total != 1 || len(queue.Items) != 1 || queue.Items[0].ID != created.ID {
		t.Fatalf("待办反馈分页错误：%+v", queue)
	}
	resolve := "/admin/feedback/" + created.ID + "/resolve"
	must(db.Exec(`CREATE FUNCTION public.feedback_fixture_reject() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION '反馈通知模拟失败'; END; $$`).Error)
	must(db.Exec(`CREATE TRIGGER feedback_fixture_atomicity BEFORE INSERT ON public.notifications FOR EACH ROW WHEN (NEW.type='feedback_reply') EXECUTE FUNCTION public.feedback_fixture_reject()`).Error)
	check(invoke("POST", resolve, operator, "failed-notice", feedback.Resolution{Reply: "未提交的回复", ExpectedVersion: 1}), 503, nil)
	var stillPending feedback.OwnDetail
	check(invoke("GET", "/me/feedback/"+created.ID, owner, "", nil), 200, &stillPending)
	if stillPending.Status != "pending" || stillPending.Reply != nil || stillPending.Version != 1 {
		t.Fatal("通知写入失败后产生了部分反馈结果")
	}
	must(db.Exec(`DROP TRIGGER feedback_fixture_atomicity ON public.notifications`).Error)
	must(db.Exec(`DROP FUNCTION public.feedback_fixture_reject()`).Error)
	type attempt struct {
		key, token, reply string
		response          *httptest.ResponseRecorder
	}
	results := make(chan attempt, 2)
	for _, job := range []attempt{{key: "first", token: operator, reply: "运营答复甲"}, {key: "second", token: second, reply: "运营答复乙"}} {
		go func() {
			job.response = invoke("POST", resolve, job.token, job.key, feedback.Resolution{Reply: job.reply, ExpectedVersion: 1})
			results <- job
		}()
	}
	winner, loser := <-results, <-results
	if winner.response.Code != 200 {
		winner, loser = loser, winner
	}
	check(winner.response, 200, nil)
	check(loser.response, 409, nil)
	var resolved feedback.AdminDetail
	check(invoke("POST", resolve, winner.token, winner.key, feedback.Resolution{Reply: winner.reply, ExpectedVersion: 1}), 200, &resolved)
	if resolved.Reply == nil || *resolved.Reply != winner.reply || resolved.ResolvedBy == nil || resolved.ResolvedAt == nil || resolved.Version != 2 {
		t.Fatal("办结回执不完整")
	}
	var stored entity.Feedback
	must(db.Where("id=?", created.ID).Take(&stored).Error)
	if len(stored.BodyCipher) == 0 || len(stored.ReplyCipher) == 0 ||
		bytes.Contains(stored.BodyCipher, []byte(long)) || bytes.Contains(stored.ReplyCipher, []byte(winner.reply)) {
		t.Fatal("反馈原文和回复未保存为密文")
	}
	var notes chat.NotificationsPage
	w := invoke("GET", "/me/notifications", owner, "", nil)
	check(w, 200, &notes)
	if len(notes.Items) != 1 || notes.Items[0].Kind != "feedback_reply" || notes.Items[0].TargetKind == nil ||
		*notes.Items[0].TargetKind != "feedback" || notes.Items[0].TargetRef == nil || *notes.Items[0].TargetRef != created.ID ||
		notes.Items[0].Read || bytes.Contains(w.Body.Bytes(), []byte(winner.reply)) {
		t.Fatalf("反馈通知引用错误、重复或含正文：%s", w.Body.String())
	}
	read := "/me/notifications/" + notes.Items[0].ID + "/read"
	version := map[string]int64{"expected_version": notes.Items[0].Version}
	check(invoke("POST", read, other, "wrong", version), 404, nil)
	var detail feedback.OwnDetail
	start := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	end := start.Add(168 * time.Hour)
	penalty := func(level, kind string, end *time.Time) string {
		row := entity.Penalty{ID: uuid.NewString(), AccountID: ownerID, Level: level, ActionKind: kind, SourceKind: "direct",
			ReasonRef: uuid.NewString(), ViolationRef: uuid.NewString(), ContentVersion: 1, StartsAt: start, EndsAt: end}
		must(db.Create(&row).Error)
		return row.ID
	}
	penalty("general", "mute", &end)
	check(invoke("GET", "/me/feedback/"+created.ID, owner, "", nil), 200, &detail)
	if detail.Body != long || detail.Reply == nil || *detail.Reply != winner.reply {
		t.Fatal("本人反馈详情缺正文或已确认回复")
	}
	check(invoke("GET", "/me/notifications", owner, "", nil), 200, &notes)
	if len(notes.Items) != 1 || notes.Items[0].Read {
		t.Fatal("禁言错藏反馈通知或改变未读")
	}
	var summary chat.NotificationSummary
	ban := penalty("severe", "ban", nil)
	check(invoke("GET", "/me/feedback/"+created.ID, owner, "", nil), 403, nil)
	check(invoke("GET", "/me/notifications", owner, "", nil), 200, &notes)
	check(invoke("GET", "/me/notifications/summary", owner, "", nil), 200, &summary)
	check(invoke("POST", read, owner, "blocked", version), 403, nil)
	if len(notes.Items) != 0 || summary.UnreadCount != 0 {
		t.Fatal("有效封禁未隐藏反馈通知及其未读数")
	}
	must(db.Model(&entity.Penalty{}).Where("id=?", ban).Update("revoked_at", time.Now()).Error)
	check(invoke("GET", "/me/notifications/summary", owner, "", nil), 200, &summary)
	if summary.UnreadCount != 1 {
		t.Fatal("解封后未恢复未读反馈通知")
	}
	check(invoke("POST", read, owner, "read", version), 200, nil)
	check(invoke("GET", "/me/notifications/summary", owner, "", nil), 200, &summary)
	if summary.UnreadCount != 0 {
		t.Fatal("反馈已读未刷新汇总")
	}
	must(db.Model(&entity.Penalty{}).Where("account_id=? AND revoked_at IS NULL", ownerID).Update("revoked_at", time.Now()).Error)
	var pending feedback.Receipt
	check(invoke("POST", "/me/feedback", owner, "before-deletion", map[string]string{"body": "测试注销和运营回复竞争"}), 201, &pending)
	privateDir := filepath.Join(t.TempDir(), "journal")
	must(os.Mkdir(privateDir, 0700))
	journal, err := privacy.NewFileJournal(filepath.Join(privateDir, "deletions.json"), codec, log)
	must(err)
	privacyService, err := privacy.New(db, journal, codec, log, privacy.Config{
		Command: cfg, Key: bytes.Repeat([]byte{80}, 32), ReceiptTTL: time.Hour, RetryDelay: time.Millisecond,
	})
	must(err)
	racing := make(chan int, 1)
	pendingResolve := "/admin/feedback/" + pending.ID + "/resolve"
	replyPending := feedback.Resolution{Reply: "并发回复", ExpectedVersion: pending.Version}
	go func() {
		racing <- invoke("POST", pendingResolve, operator, "race", replyPending).Code
	}()
	deletion, err := privacyService.Request(context.Background(), owner, "delete-feedback-owner", "feedback_delete",
		privacy.DeletionInput{Confirmation: "delete_account", ExpectedVersion: 1})
	must(err)
	if status := <-racing; status != 200 && status != 404 {
		t.Fatalf("注销与回复并发结果无效：%d", status)
	}
	check(invoke("POST", pendingResolve, operator, "after-barrier", replyPending), 404, nil)
	check(invoke("GET", "/admin/feedback/"+created.ID, operator, "", nil), 404, nil)
	check(invoke("GET", "/me/feedback/"+created.ID, owner, "", nil), 401, nil)
	check(invoke("GET", "/me/notifications/summary", owner, "", nil), 401, nil)
	check(invoke("POST", read, owner, "after-deletion", version), 401, nil)
	processed, err := privacyService.ProcessNext(context.Background(), "account")
	must(err)
	status, err := privacyService.Status(context.Background(), "feedback_delete", deletion.Receipt)
	must(err)
	if !processed || status.Status != "completed" {
		t.Fatalf("反馈账号的清理任务未完成：%+v", status)
	}
	for _, probe := range []struct {
		model any
		where string
		args  []any
	}{
		{&entity.Feedback{}, "account_id=?", []any{ownerID}},
		{&entity.Notification{}, "recipient_id=? OR (type='feedback_reply' AND target_ref IN ?)", []any{ownerID, []string{created.ID, pending.ID}}},
		{&entity.AccessAudit{}, "subject_ref IN ?", []any{[]string{created.ID, pending.ID}}},
		{&entity.CommandReceipt{}, "result_ref IN ?", []any{[]string{created.ID, pending.ID}}},
	} {
		var remaining int64
		must(db.Model(probe.model).Where(probe.where, probe.args...).Count(&remaining).Error)
		if remaining != 0 {
			t.Fatalf("注销后残留 %T：%d", probe.model, remaining)
		}
	}
}
