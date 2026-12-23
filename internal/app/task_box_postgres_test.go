package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/execution/durable"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

type boxFixture struct {
	db                                    *gorm.DB
	router                                *gin.Engine
	student, owner, admin, reviewer, wish string
	super                                 string
	moderation                            *moderation.Service
}

func testBox(t *testing.T) boxFixture {
	return testBoxWithReview(t, nil)
}

// testBoxWithReview 模拟微信对指定评论场景文本要求复核，词库及审核进程仍使用真实实现。
func testBoxWithReview(t *testing.T, needsReview func(string) bool) boxFixture {
	t.Helper()
	dsn := testconfig.Value("wish_lifecycle_test_dsn")
	if dsn == "" {
		t.Skip("需隔离原生 PostgreSQL")
	}
	db, _, _ := applicationDatabase(t, dsn)
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	fixture, err := os.ReadFile("testdata/hashtags.sql")
	must(err)
	must(db.Exec(string(fixture)).Error)
	actor := func(role string) string {
		id, token := uuid.NewString(), uuid.NewString()
		hash := sha256.Sum256([]byte(token))
		session := entity.Session{ID: uuid.NewString(), TokenHash: hash[:], AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}
		switch role {
		case "owner":
			id = "dc020043-0000-4000-8000-000000000001"
			session.AccountID = &id
		case "sender":
			must(db.Create(&entity.Account{ID: id, Nickname: "出题人", Verification: "verified", IdentityTags: json.RawMessage(`{"campus":"wushan"}`)}).Error)
			session.AccountID = &id
		default:
			name := "box-" + id
			permissions := json.RawMessage("[]")
			if role == "operations" {
				permissions = json.RawMessage(`["task_box_configuration","task_box_history"]`)
			}
			must(db.Create(&entity.AdminAccount{ID: id, LoginName: &name, PasswordHash: &name, CommunityPermissions: permissions}).Error)
			if role != "operations" {
				must(db.Create(&entity.AdminRoleBinding{AdminID: id, Role: role}).Error)
			}
			session.AdminID = &id
		}
		must(db.Create(&session).Error)
		return token
	}
	log := zap.NewNop()
	codec, err := securedata.New(local.Keys{Key: bytes.Repeat([]byte{71}, 32), Logger: log}, log)
	must(err)
	cfg := command.Config{Timeout: 8 * time.Second, LockTimeout: time.Second, ReceiptTTL: time.Hour, MaxAttempts: 3}
	s, err := wish.NewService(db, log, codec, nil, wish.ServiceConfig{Command: cfg, ReceiptKey: bytes.Repeat([]byte{72}, 32)})
	must(err)
	adapter := candidateAdapter{}
	identities, err := whisper.NewService(db, log, codec, adapter, adapter, moderation.WhisperReviewSink{Logger: log}, whisper.Config{
		Command: cfg, Enabled: true, ReceiptKey: bytes.Repeat([]byte{73}, 32), CursorKey: bytes.Repeat([]byte{74}, 32),
	})
	must(err)
	s.SetCommentIdentities(identities)
	s.SetPublicTextCheck(func(_ context.Context, _ *gorm.DB, _ string, scene int, fields []string) error {
		if scene == 2 && needsReview != nil && needsReview(strings.Join(fields, "\n")) {
			return command.ErrContentReview
		}
		return nil
	})
	review, err := moderation.New(db, log, codec, moderation.Config{Command: cfg, CursorKey: bytes.Repeat([]byte{75}, 32), MaxEntries: 50})
	must(err)
	super := actor("super_admin")
	ctx := context.Background()
	for _, kind := range []string{"crisis", "school", "ordinary_violation"} {
		wl, err := review.CreateWordlist(ctx, super, uuid.NewString(), "", moderation.WordlistInput{Kind: kind, Entries: []string{"测试词" + kind}, ExpectedVersion: 1})
		must(err)
		var head entity.WordlistHead
		must(db.Take(&head, "kind=?", kind).Error)
		_, err = review.PublishWordlist(ctx, super, uuid.NewString(), "", wl.ID, moderation.WordlistPublish{ExpectedVersion: wl.Version, ExpectedHeadVersion: head.Version})
		must(err)
	}
	s.SetImages(nil, publishingFixtureImageScanner{t}, nil)
	router := gin.New()
	router.Use(httpapi.WishIdentityCapability())
	httpapi.RegisterTaskBox(router, s)
	must(httpapi.RegisterWishes(router, s))
	must(httpapi.RegisterAdminWishContent(router, review, s))
	httpapi.RegisterWishComments(router, s)
	must(httpapi.RegisterModeration(router, review))
	return boxFixture{db, router, actor("sender"), actor("owner"), actor("operations"), actor("review_operator"), "dc020043-0000-4000-8000-000000000011", super, review}
}

func (f boxFixture) screen(t *testing.T) {
	t.Helper()
	log := zap.NewNop()
	codec, err := securedata.New(local.Keys{Key: bytes.Repeat([]byte{71}, 32), Logger: log}, log)
	if err != nil {
		t.Fatal(err)
	}
	worker := moderation.TaskBoxScreening{DB: f.db, Codec: codec}
	for range 100 {
		result, err := worker.ProcessNext(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if result.Missing {
			return
		}
	}
	t.Fatal("筛查未排空")
}

func (f boxFixture) scanWish(t *testing.T) {
	t.Helper()
	f.scanWishWithPauses(t, command.TaskBoxPauses{})
}

func (f boxFixture) scanWishWithPauses(t *testing.T, pauses command.TaskBoxPauses) {
	t.Helper()
	cfg := moderation.WorkerConfig{TaskBox: pauses, AnalysisTimeout: time.Second, Consumer: durable.ConsumerConfig{Timeout: 8 * time.Second, LockTimeout: time.Second, RetryDelay: time.Millisecond, MaxAttempts: 3}}
	log := zap.NewNop()
	codec, err := securedata.New(local.Keys{Key: bytes.Repeat([]byte{71}, 32), Logger: log}, log)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := moderation.NewWorker(f.db, log, codec, publishingFixtureAdapter{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if out, e := worker.ProcessNext(context.Background()); e != nil || !out.Applied {
		t.Fatal("审核上架失败", out, e)
	}
}

func (f boxFixture) publish(t *testing.T) entity.Wish {
	t.Helper()
	f.scanWish(t)
	var current entity.Wish
	if err := f.db.Take(&current, "id=?", f.wish).Error; err != nil || current.State != "published" || current.ExpiresAt != nil {
		t.Fatal("任务盒未永久公开", current.State, err)
	}
	return current
}

func (f boxFixture) open(t *testing.T, event string) {
	t.Helper()
	if err := f.db.Exec("SELECT pg_sleep(greatest(0,extract(epoch from (opens_at-clock_timestamp())))) FROM public.task_box_events WHERE id=?", event).Error; err != nil {
		t.Fatal(err)
	}
}

func (f boxFixture) request(token, method, path, body, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Task-Box-Version", "1")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key == "" {
		key = uuid.NewString()
	}
	req.Header.Set("Idempotency-Key", key)
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func confirmedBoxTask(legacy string) string {
	return strings.TrimSuffix(legacy, "}") + `,"sealed_preview_version":1,"identity":{"mode":"semi","dictionary_version":1,"tags":{"campus":"wushan"}},"expected_profile_version":1}`
}

func (f boxFixture) newSender(t *testing.T) string {
	t.Helper()
	id, token := uuid.NewString(), uuid.NewString()
	hash := sha256.Sum256([]byte(token))
	if err := f.db.Create(&entity.Account{ID: id, Nickname: "投递人", Verification: "verified", IdentityTags: json.RawMessage(`{"campus":"wushan"}`)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Create(&entity.Session{ID: uuid.NewString(), TokenHash: hash[:], AccountID: &id, AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	return token
}

// TestPostgresTaskBox 验证独立授权、跨时核实、封存、早审、停收、按期公开和逐条反馈。
func TestPostgresTaskBox(t *testing.T) {
	f := testBox(t)
	if err := f.db.Transaction(func(tx *gorm.DB) error {
		_, e := adminauth.AuthorizeCommunity(t.Context(), tx, f.admin, "")
		return e
	}); err != command.ErrForbidden {
		t.Fatal("任务盒专岗获得通用征集权限", err)
	}
	request := f.request
	call := func(token, method, path, body, key string, status int) map[string]any {
		t.Helper()
		rec := request(token, method, path, body, key)
		if rec.Code != status {
			t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body)
		}
		var v struct{ Data map[string]any }
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v.Data
	}
	config := fmt.Sprintf(`{"name":"冬日","description":"测试","category":"任务盒","tag":"#冬日","kinds":["运动"],"starts_at":%q,"opens_at":%q}`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), time.Now().Add(5*time.Second).UTC().Format(time.RFC3339))
	var incomplete map[string]any
	if err := json.Unmarshal([]byte(config), &incomplete); err != nil {
		t.Fatal(err)
	}
	delete(incomplete, "starts_at")
	missing, _ := json.Marshal(incomplete)
	call(f.admin, "POST", "admin/task-box-events", string(missing), "", 400)
	event := call(f.admin, "POST", "admin/task-box-events", config, "", 200)["id"].(string)
	toggle := "admin/task-box-events/" + event + "/enabled"
	call(f.admin, "PUT", toggle, `{"enabled":true,"expected_version":1}`, "", 200)
	call(f.admin, "PUT", toggle, `{"enabled":false,"expected_version":1}`, "", 409)
	call(f.admin, "PUT", "admin/task-box-events/"+event, strings.TrimSuffix(strings.Replace(config, "#冬日", "#新年", 1), "}")+`,"expected_version":2}`, "", 409)
	overlap := call(f.admin, "POST", "admin/task-box-events", config, "", 200)["id"].(string)
	call(f.admin, "PUT", "admin/task-box-events/"+overlap+"/enabled", `{"enabled":true,"expected_version":1}`, "", 409)
	// 新建走正常心愿接口，使用合成检测器和实际审核消费者执行上架。
	input := fmt.Sprintf(`{"category":"task_box","title":"周末","body":"给我的周末出个任务","campus":"wushan","task_box_event_id":%q,"expected_task_box_event_version":2}`, event)
	createKey, editKey, submitKey := uuid.NewString(), uuid.NewString(), uuid.NewString()
	draft := call(f.owner, "POST", "wishes", input, createKey, 201)
	f.wish = draft["id"].(string)
	edit := strings.TrimSuffix(strings.Replace(input, "周末", "周末计划", 1), "}") + `,"expected_version":1}`
	for range 2 {
		saved := call(f.owner, "PUT", "wishes/"+f.wish+"/content", edit, editKey, 200)
		replay := call(f.owner, "POST", "wishes", input, createKey, 201)
		for _, item := range []map[string]any{saved, replay} {
			if item["id"] != f.wish || item["task_box_event_id"] != event || item["version"] != float64(2) || item["content_version"] != float64(2) || item["body"] != nil {
				t.Fatal("编辑与建稿重放应回读当前本人版本", item)
			}
		}
	}
	for range 2 {
		submitted := call(f.owner, "POST", "wishes/"+f.wish+"/submit-review", `{"expected_version":2,"content_version":2,"publish_intent":true}`, submitKey, 202)
		if draft["task_box_event_id"] != event || submitted["task_box_event_id"] != event || submitted["current_state"] != "pending_review" {
			t.Fatal("回执归属或进度错误", draft, submitted)
		}
	}
	own := call(f.owner, "GET", "me/wishes/"+f.wish, "", "", 200)
	ownerHistory := call(f.owner, "GET", "me/task-boxes?role=owner", "", "", 200)
	if own["review_stage"] != "processing" || ownerHistory["items"].([]any)[0].(map[string]any)["review_stage"] != "processing" {
		t.Fatal("本人进度", own, ownerHistory)
	}
	const pending = "admin/moderation-tasks?status=processing&page=1&kind="
	queued := call(f.reviewer, "GET", pending+"task_box_wish", "", "", 200)
	if queued["total"] != float64(1) || queued["delayed_total"] != float64(0) {
		t.Fatal("待扫描进度", queued)
	}
	first := queued["items"].([]any)[0].(map[string]any)
	if first["event_name"] != "冬日" || first["status"] != "pending" || first["review_stage"] != "processing" || first["body"] != nil || first["title"] != nil {
		t.Fatal("进度投影", first)
	}
	if call(f.reviewer, "GET", pending+"wish", "", "", 200)["total"] != float64(0) {
		t.Fatal("任务盒进入普通进度")
	}
	call(f.reviewer, "GET", pending+"message", "", "", 400)
	if err := f.db.Exec("UPDATE public.moderation_tasks SET created_at=now()-interval '6 minutes' WHERE id=?", first["id"]).Error; err != nil {
		t.Fatal(err)
	}
	delayed := call(f.reviewer, "GET", pending+"task_box_wish", "", "", 200)
	if delayed["delayed_total"] != float64(1) || delayed["items"].([]any)[0].(map[string]any)["status"] != "delayed" || call(f.owner, "GET", "me/wishes/"+f.wish, "", "", 200)["review_stage"] != "delayed" {
		t.Fatal("延迟统计应与本人和管理端进度一致", delayed)
	}
	call(f.reviewer, "GET", "admin/moderation-tasks/"+first["id"].(string), "", "", 404)
	call(f.admin, "GET", pending+"task_box_wish", "", "", 403)
	current := f.publish(t)
	if call(f.reviewer, "GET", pending+"task_box_wish", "", "", 200)["total"] != float64(0) {
		t.Fatal("自动上架后进度未清除")
	}
	tasks := "wishes/" + f.wish + "/task-box-tasks"
	legacy := fmt.Sprintf(`{"kind":"运动","body":"去操场","expected_post_version":%d,"expected_task_box_event_version":2}`, current.Version)
	call(f.student, "POST", tasks, legacy, "", 409)
	send := confirmedBoxTask(legacy)
	for _, bad := range []string{" ", strings.Repeat("甲", 501), `\ud800`} {
		call(f.student, "POST", tasks, strings.Replace(send, "去操场", bad, 1), "", 400)
	}
	call(f.student, "POST", tasks, strings.TrimSuffix(legacy, "}")+`,"identity":{"forged":true},"expected_profile_version":1}`, "", 400)
	unknown := uuid.NewString()
	if call(f.student, "POST", "me/task-box-receipts/resolve", fmt.Sprintf(`{"key":%q,"wish_id":%q}`, unknown, f.wish), "", 200)["status"] != "not_accepted" {
		t.Fatal("未封闭原键")
	}
	call(f.student, "POST", tasks, send, unknown, 409)
	key := uuid.NewString()
	// 同时重试只创建一个根楼。主动再次投递同文仍须创建独立任务。
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 8)
	for range cap(results) {
		go func() {
			<-start
			results <- request(f.student, "POST", tasks, send, key)
		}()
	}
	started := time.Now()
	close(start)
	task := ""
	for range cap(results) {
		rec := <-results
		var response struct{ Data struct{ ID string } }
		if rec.Code != 202 || json.Unmarshal(rec.Body.Bytes(), &response) != nil || response.Data.ID == "" || task != "" && response.Data.ID != task {
			t.Fatalf("并发重放未收敛 HTTP %d", rec.Code)
		}
		task = response.Data.ID
	}
	t.Logf("同键并发 %d 次，全部返回同一任务，用时 %s", cap(results), time.Since(started))
	call(f.student, "POST", tasks, strings.Replace(send, "去操场", "去图书馆", 1), key, 409)
	second := call(f.student, "POST", tasks, strings.Replace(send, "去操场", "测试词crisis", 1), "", 202)["id"].(string)
	call(f.owner, "POST", tasks, send, "", 403)
	call(f.admin, "GET", "admin/task-box-reviews", "", "", 403)
	autoApprove := func(id string) {
		t.Helper()
		f.screen(t)
		var entry entity.TaskBoxEntry
		if err := f.db.Take(&entry, "id=?", id).Error; err != nil || entry.Status != "approved" || entry.Screening != "clear" || entry.Version != 2 || entry.VisibleFrom == nil {
			t.Fatal("无风险内容未自动通过", entry.Type, entry.Status, err)
		}
	}
	call(f.reviewer, "POST", "admin/task-box-reviews/"+task+"/decision", `{"expected_version":1,"decision":"approve"}`, "", 409)
	autoApprove(task)
	checkCount := func(want float64) {
		t.Helper()
		detail := call(f.student, "GET", "wishes/"+f.wish, "", "", 200)["public"].(map[string]any)
		if detail["comment_count"] != want {
			t.Fatalf("评论统计不一致，期望 %v，实际 %v", want, detail["comment_count"])
		}
	}
	checkCount(0)
	for _, user := range []string{f.student, f.owner, ""} {
		result := call(user, "GET", tasks, "", "", 200)
		raw, _ := json.Marshal(result)
		if bytes.Contains(raw, []byte("去操场")) || len(result["items"].([]any)) != 0 || user == f.student && len(result["mine"].([]any)) != 2 {
			t.Fatal("封存读取或幂等失效")
		}
	}
	call(f.admin, "PUT", toggle, `{"enabled":false,"expected_version":2}`, "", 200)
	call("", "GET", "task-box-events/"+event, "", "", 404)
	if page := call("", "GET", "task-box-events/history", "", "", 200); page["total"] != float64(0) {
		t.Fatal("提前停收的期次在原开盒时间前进入往期")
	}
	paused := call(f.admin, "GET", "admin/task-box-events/"+event+"/history", "", "", 200)
	logs := paused["logs"].([]any)
	if len(logs) != 3 || logs[0].(map[string]any)["enabled"] != false || logs[1].(map[string]any)["enabled"] != true || logs[2].(map[string]any)["name"] != "冬日" {
		t.Fatal("启停快照不一致")
	}
	for _, name := range []string{"tasks", "comments", "task_count", "completed_count"} {
		if _, ok := paused["items"].([]any)[0].(map[string]any)[name]; ok {
			t.Fatal("运营历史泄露封存数据")
		}
	}
	call(f.student, "POST", tasks, send, "", 409)
	f.open(t, event)
	archive := call("", "GET", "task-box-events/history?page=1&page_size=1", "", "", 200)
	if items := archive["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != event ||
		call("", "GET", "task-box-events/"+event, "", "", 200)["phase"] != "closed" {
		t.Fatal("到点开盒后未能从往期访问关闭期次")
	}
	call("", "GET", "task-box-events/"+overlap, "", "", 404)
	resolved := call(f.student, "POST", "me/task-box-receipts/resolve", fmt.Sprintf(`{"key":%q,"wish_id":%q}`, key, f.wish), "", 200)
	if resolved["id"] != task {
		t.Fatal("跨期核实丢失原结果")
	}
	if len(call("", "GET", tasks, "", "", 200)["items"].([]any)) != 1 {
		t.Fatal("提前停收影响开盒")
	}
	checkCount(1)
	// 隔离版本不能通过普通审核，危机岗判为误报后也必须重新走人工审核。
	call(f.reviewer, "POST", "admin/task-box-reviews/"+second+"/decision", `{"expected_version":1,"decision":"approve"}`, "", 409)
	var crisis entity.EvidenceCrisisCase
	if err := f.db.Take(&crisis, "source_entity_id=? AND content_type='task_box_task'", second).Error; err != nil {
		t.Fatal(err)
	}
	queues, queueErr := readQueues(t.Context(), f.db)
	if queueErr != nil {
		t.Fatal(queueErr)
	}
	var careDue int64
	for _, q := range queues {
		if q.Kind == "content_care" {
			careDue += q.Due
		}
	}
	if careDue != 1 {
		t.Fatalf("关怀待办数不符 %d", careDue)
	}
	if _, err := f.moderation.ActOnCrisis(context.Background(), f.super, uuid.NewString(), "", crisis.ID, moderation.CrisisCommand{ExpectedVersion: crisis.Version, Reason: "合成样例误报"}, true); err != nil {
		t.Fatal(err)
	}
	f.screen(t)
	checkCount(1)
	call(f.reviewer, "POST", "admin/task-box-reviews/"+second+"/decision", `{"expected_version":1,"decision":"approve"}`, "", 200)
	checkCount(2)
	reply := call(f.owner, "POST", "task-box-tasks/"+second+"/replies", `{"body":"好主意","expected_version":2}`, "", 200)["id"].(string)
	autoApprove(reply)
	checkCount(3)
	riskyReply := call(f.owner, "POST", "task-box-tasks/"+second+"/replies", `{"body":"测试词school","expected_version":2}`, "", 200)["id"].(string)
	f.screen(t)
	checkCount(3)
	call(f.reviewer, "POST", "admin/task-box-reviews/"+riskyReply+"/decision", `{"expected_version":1,"decision":"reject","reason":"涉校复核"}`, "", 200)
	// 普通讨论与任务楼分别计数。撤回根楼时只移除该楼的任务贡献，保留其公开回复。
	var openedPost entity.Wish
	if err := f.db.Take(&openedPost, "id=?", f.wish).Error; err != nil {
		t.Fatal(err)
	}
	call(f.student, "POST", "wishes/"+f.wish+"/comments", fmt.Sprintf(`{"body":"谢谢分享","expected_post_version":%d,"expected_comments_epoch":%d}`, openedPost.Version, openedPost.CommentsEpoch), "", 202)
	f.scanWish(t)
	linkedPath := "admin/task-box-events/" + event + "/wishes/" + f.wish
	verifyTotals := func(tasks, comments float64) {
		t.Helper()
		checkCount(comments)
		item := f.previewRead(t, f.admin, linkedPath, 200)
		if item["task_count"] != tasks || item["comment_count"] != comments {
			t.Fatal("关联心愿统计不一致", item["task_count"], item["comment_count"])
		}
	}
	verifyTotals(2, 4)
	discussion := f.previewRead(t, f.admin, linkedPath+"/comments", 200)
	if discussion["total"] != float64(1) || discussion["items"].([]any)[0].(map[string]any)["kind"] != "comment" {
		t.Fatal("普通讨论误归为作者补充")
	}
	call(f.student, "POST", "task-box-tasks/"+second+"/withdraw", `{"expected_version":2}`, "", 200)
	verifyTotals(1, 3)
	roots := f.previewRead(t, f.admin, linkedPath+"/tasks", 200)
	if roots["total"] != float64(2) {
		t.Fatal("关联页未保留有回复的占位")
	}
	f.previewRead(t, f.admin, linkedPath+"/tasks/"+second+"/replies?expected_version=2", 409)
	if res := f.previewRead(t, f.admin, linkedPath+"/tasks/"+second+"/replies?expected_version=3", 200); res["total"] != float64(1) {
		t.Fatal("关联页丢失有效回复")
	}
	// 撤回有公开回复的楼只保留占位，保留的讨论不影响另一条任务的反馈。
	liveTask := func() map[string]any {
		t.Helper()
		page := call("", "GET", tasks, "", "", 200)
		rows := page["items"].([]any)
		if page["task_count"] != float64(1) {
			t.Fatal("撤回占位仍计为任务")
		}
		if len(rows) != 2 {
			t.Fatal("缺失撤回占位")
		}
		var visible map[string]any
		for _, raw := range rows {
			item := raw.(map[string]any)
			if item["id"] == task {
				visible = item
			} else if item["body"] != nil || item["status"] != "withdrawn" {
				t.Fatal("撤回后仍读到正文")
			}
		}
		if visible == nil {
			t.Fatal("缺失公开任务")
		}
		return visible
	}
	feedback := "task-box-tasks/" + task + "/feedback"
	photos := []string{}
	for i := range 3 {
		photos = append(photos, f.upload(t, task, i))
	}
	body := fmt.Sprintf(`{"body":"已完成","image_ids":["%s"],"expected_version":2}`, strings.Join(photos, `","`))
	call(f.owner, "POST", feedback, strings.Replace(body, photos[0], photos[1], 1), "", 400)
	call(f.student, "POST", feedback, body, "", 403)
	rejected := call(f.owner, "POST", feedback, strings.Replace(body, "已完成", "测试词ordinary_violation", 1), "", 200)["id"].(string)
	if err := f.db.Exec("UPDATE public.task_box_entries SET image_refs=jsonb_build_array(?::uuid,?::uuid,?::uuid,?::uuid) WHERE id=?", photos[0], photos[1], photos[2], photos[0], rejected).Error; err == nil || !strings.Contains(err.Error(), "23514") {
		t.Fatalf("超出三图上限未被数据库约束拒绝 %v", err)
	}
	f.screen(t)
	call(f.reviewer, "POST", "admin/task-box-reviews/"+rejected+"/decision", `{"expected_version":1,"decision":"reject","reason":"请补充文字说明"}`, "", 200)
	ownerDetail := call(f.owner, "GET", tasks, "", "", 200)
	ownerText, _ := json.Marshal(ownerDetail)
	if !bytes.Contains(ownerText, []byte("请补充文字说明")) || liveTask()["feedback"] != nil {
		t.Fatal("驳回详情披露错误")
	}
	id := call(f.owner, "POST", feedback, body, "", 200)["id"].(string)
	if liveTask()["feedback"] != nil {
		t.Fatal("未审反馈泄露")
	}
	f.photo(t, photos[0], id, 1, 404)
	autoApprove(id)
	f.photo(t, photos[0], id, 2, 200)
	// 通过后撤回，再重提并验证历史图片即刻失效。
	call(f.owner, "POST", "me/task-box-feedback/"+id+"/withdraw", `{"expected_version":2}`, "", 200)
	f.photo(t, photos[0], id, 2, 404)
	ownerText, _ = json.Marshal(call(f.owner, "GET", tasks, "", "", 200))
	if bytes.Contains(ownerText, []byte("请补充文字说明")) {
		t.Fatal("撤回后恢复了更早的驳回稿")
	}
	id = call(f.owner, "POST", feedback, body, "", 200)["id"].(string)
	autoApprove(id)
	call(f.owner, "POST", feedback, body, "", 409)
	if liveTask()["feedback"] == nil {
		t.Fatal("反馈未公开")
	}
	history := "admin/task-box-events/" + event + "/history"
	for filter, want := range map[string]float64{"": 1, "?completion=done": 1, "?completion=todo": 0, "?page=2&page_size=1": 1} {
		page := call(f.admin, "GET", history+filter, "", "", 200)
		if page["total"] != want || strings.HasPrefix(filter, "?page=2") && len(page["items"].([]any)) != 0 {
			t.Fatal("运营历史分页统计有误")
		}
	}
	sent := map[string]bool{}
	for i := 1; i <= 2; i++ {
		page := call(f.student, "GET", fmt.Sprintf("me/task-boxes?role=sender&page_size=1&page=%d", i), "", "", 200)
		items := page["items"].([]any)
		if len(items) != 1 || page["total"] != float64(2) {
			t.Fatal("出题历史页长错误")
		}
		row := items[0].(map[string]any)
		sent[row["id"].(string)] = true
		if (row["id"] == task) != (row["task"] != nil) {
			t.Fatal("本人公开状态有误")
		}
	}
	if len(sent) != 2 {
		t.Fatal("本人历史重复")
	}
	call(f.student, "POST", "task-box-tasks/"+id+"/report", `{"expected_version":1,"reason":"错版"}`, "", 409)
	if call("", "GET", tasks+"?page_size=1", "", "", 200)["completed_count"] != float64(1) {
		t.Fatal("完成总数不能随页长变化")
	}
	report := call(f.student, "POST", "task-box-tasks/"+id+"/report", `{"reason":"内容有疑问","expected_version":2}`, "", 200)["id"].(string)
	f.screen(t)
	reports := call(f.reviewer, "GET", "admin/task-box-reviews?type=report", "", "", 200)
	counts := call(f.reviewer, "GET", "admin/task-box-reviews?type=report&count_only=1", "", "", 200)
	if counts["total"] != float64(1) || len(counts["items"].([]any)) != 0 {
		t.Fatal("只读统计返回正文或数量错误", counts)
	}
	if reports["total"] != float64(1) {
		t.Fatal("无法核对本版反馈举报")
	}
	call(f.reviewer, "POST", "admin/task-box-reviews/"+report+"/decision", `{"decision":"reject","reason":"合成复核","expected_version":1}`, "", 200)
	call(f.student, "GET", "wishes/"+f.wish, "", "", 200)
	call(f.student, "GET", "me/task-boxes?role=sender", "", "", 200)
	call(f.student, "PUT", "task-box-tasks/"+task, `{"body":"新任务","expected_version":2}`, "", 200)
	f.photo(t, photos[0], id, 2, 404)
	checkCount(2)
	if len(call("", "GET", tasks, "", "", 200)["items"].([]any)) != 1 {
		t.Fatal("改稿后仍显示旧状态")
	}
	f.screen(t)
	if updated := liveTask(); updated["body"] != "新任务" || updated["feedback"] != nil || updated["version"] != float64(4) {
		t.Fatal("开盒后改稿未独立自动通过或沿用了旧版反馈")
	}
	f.photo(t, photos[0], id, 2, 404)
	call(f.student, "PUT", "task-box-tasks/"+task, `{"body":"撤回前改稿","expected_version":4}`, "", 200)
	call(f.student, "POST", "task-box-tasks/"+task+"/withdraw", `{"expected_version":3}`, "", 200)
	f.screen(t)
	call(f.student, "POST", "task-box-tasks/"+reply+"/withdraw", `{"expected_version":2}`, "", 403)
	call(f.owner, "POST", "task-box-tasks/"+reply+"/withdraw", `{"expected_version":2}`, "", 200)
	checkCount(1)
	if call("", "GET", tasks, "", "", 200)["total"] != float64(0) {
		t.Fatal("最后一条回复撤回后仍有空占位")
	}
	// 已开盒讨论复用评论送审，普通评论与任务盒讨论在扫描前后各自只属于一个队列。
	ordinary := call(f.owner, "POST", "wishes", `{"category":"help","body":"普通评论测试","campus":"wushan"}`, "", 201)["id"].(string)
	call(f.owner, "POST", "wishes/"+ordinary+"/submit-review", `{"expected_version":1,"content_version":1,"publish_intent":true}`, "", 202)
	f.scanWish(t)
	for _, id := range []string{ordinary, f.wish} {
		var post entity.Wish
		if err := f.db.Take(&post, "id=?", id).Error; err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"body":"测试词ordinary_violation","expected_post_version":%d,"expected_comments_epoch":%d}`, post.Version, post.CommentsEpoch)
		call(f.student, "POST", "wishes/"+id+"/comments", body, "", 202)
	}
	for _, status := range []string{"processing", "human_required"} {
		for _, kind := range []string{"wish_comment", "task_box_comment"} {
			path := "admin/moderation-tasks?kind=" + kind + "&page=1&status=" + status
			page := call(f.reviewer, "GET", path, "", "", 200)
			if page["total"] != float64(1) {
				t.Fatal("讨论队列归属或数量错误", kind, status, page)
			}
			row := page["items"].([]any)[0].(map[string]any)
			if (row["task_box_event_id"] == event) != (kind == "task_box_comment") {
				t.Fatal("讨论期次归属错误", row)
			}
			if status == "human_required" {
				call(f.reviewer, "GET", "admin/moderation-tasks/"+row["id"].(string), "", "", 200)
			}
		}
		if status == "processing" {
			f.scanWish(t)
			f.scanWish(t)
		}
	}
	if err := f.db.Exec("UPDATE public.wishes SET comments_open=false,comments_epoch=comments_epoch+1 WHERE id=?", f.wish).Error; err != nil {
		t.Fatal(err)
	}
	if page := call(f.reviewer, "GET", "admin/moderation-tasks?kind=task_box_comment&count_only=1", "", "", 200); page["total"] != float64(0) {
		t.Fatal("已关闭的讨论仍在统计中", page)
	}

}

func boxPNG(t *testing.T, n int) []byte {
	t.Helper()
	var raw bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for i := range img.Pix {
		img.Pix[i] = byte(i*i + n)
	}
	if err := png.Encode(&raw, img); err != nil {
		t.Fatal(err)
	}
	return testconfig.ImageUploadFixture(raw.Bytes())
}
func (f boxFixture) upload(t *testing.T, task string, n int) string {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	if err := w.WriteField("task_id", task); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteField("expected_version", "2"); err != nil {
		t.Fatal(err)
	}
	part, err := w.CreateFormFile("file", "test.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write(boxPNG(t, n)); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/api/v1/task-box-feedback-images", &b)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("X-Task-Box-Version", "1")
	req.Header.Set("Authorization", "Bearer "+f.owner)
	req.Header.Set("Idempotency-Key", uuid.NewString())
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	var v struct{ Data struct{ ID string } }
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &v) != nil || v.Data.ID == "" {
		t.Fatal("上传反馈图片失败", rec.Code, rec.Body)
	}
	return v.Data.ID
}

func (f boxFixture) photo(t *testing.T, id, feedback string, version, status int) {
	t.Helper()
	req := httptest.NewRequest("GET", fmt.Sprintf("/api/v1/task-box-feedback-images/%s?feedback_id=%s&expected_version=%d", id, feedback, version), nil)
	req.Header.Set("X-Task-Box-Version", "1")
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	if rec.Code != status || status == http.StatusOK && !strings.HasPrefix(http.DetectContentType(rec.Body.Bytes()), "image/") {
		t.Fatal("反馈图片鉴权失败", rec.Code, status)
	}
}

// TestPostgresTaskBoxReviewSplit 在交错投稿和扫描后复核两个工作区的分页、编号检索及统计。
func TestPostgresTaskBoxReviewSplit(t *testing.T) {
	f := testBox(t)
	call := func(token, method, path, body string, status int) map[string]any {
		t.Helper()
		rec := f.request(token, method, path, body, "")
		var result struct{ Data map[string]any }
		if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &result) != nil {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return result.Data
	}
	config := fmt.Sprintf(`{"name":"分域","description":"分页","category":"任务盒","tag":"#冬日","kinds":["运动"],"starts_at":%q,"opens_at":%q}`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	event := call(f.admin, "POST", "admin/task-box-events", config, 200)["id"].(string)
	call(f.admin, "PUT", "admin/task-box-events/"+event+"/enabled", `{"enabled":true,"expected_version":1}`, 200)
	for i := range 4 {
		input := fmt.Sprintf(`{"category":"help","body":"测试词ordinary_violation%d","campus":"wushan"}`, i)
		if i%2 == 1 {
			input = fmt.Sprintf(`{"category":"task_box","title":"周末","body":"测试词ordinary_violation%d","campus":"wushan","task_box_event_id":%q,"expected_task_box_event_version":2}`, i, event)
		}
		owner := f.owner
		if i == 3 {
			owner = f.student
		}
		id := call(owner, "POST", "wishes", input, 201)["id"].(string)
		call(owner, "POST", "wishes/"+id+"/submit-review", `{"expected_version":1,"content_version":1,"publish_intent":true}`, 202)
		f.scanWish(t)
		if stage := call(owner, "GET", "me/wishes/"+id, "", 200)["review_stage"]; stage != "human_required" {
			t.Fatal("人工阶段", stage)
		}
	}
	const base = "admin/moderation-tasks?limit=1&page="
	seen := map[string]bool{}
	for _, kind := range []string{"wish", "task_box_wish"} {
		for page := 1; page <= 2; page++ {
			data := call(f.reviewer, "GET", fmt.Sprintf("%s%d&kind=%s", base, page, kind), "", 200)
			if data["total"] != float64(2) {
				t.Fatal("分域总数错误", data)
			}
			item := data["items"].([]any)[0].(map[string]any)
			id := item["id"].(string)
			if seen[id] || (item["task_box_event_id"] == event) != (kind == "task_box_wish") {
				t.Fatal("分页重复或归属错误", data)
			}
			seen[id] = true
			expected := float64(1)
			if kind == "task_box_wish" {
				expected = 0
			}
			if call(f.reviewer, "GET", base+"1&status=all&q="+id, "", 200)["total"] != expected {
				t.Fatal("全部检索跨域")
			}
		}
	}
	if call(f.reviewer, "GET", base+"1", "", 200)["total"] != float64(2) {
		t.Fatal("默认审核混入任务盒")
	}
	const count = "admin/moderation-tasks?kind=task_box_wish&count_only=1"
	before := call(f.reviewer, "GET", count, "", 200)
	if before["total"] != float64(2) || len(before["items"].([]any)) != 0 || before["next_cursor"] != nil {
		t.Fatal("页签计数应只返回待办数", before)
	}
	call(f.admin, "GET", count, "", 403)
	for _, suffix := range []string{"&count_only=1", "&status=processing", "&page=2", "&cursor=abc"} {
		call(f.reviewer, "GET", count+suffix, "", 400)
	}
	// 同一作者凭据代次失效时，原审核任务不再可访问，页签统计和筛选列表应同时剔除。
	if err := f.db.Exec("UPDATE public.accounts SET auth_epoch=auth_epoch+1 WHERE id='dc020043-0000-4000-8000-000000000001'").Error; err != nil {
		t.Fatal(err)
	}
	if call(f.reviewer, "GET", count, "", 200)["total"] != float64(1) {
		t.Fatal("第一位愿主失效不应影响其他愿主的任务盒")
	}
	hash := sha256.Sum256([]byte(f.student))
	if err := f.db.Exec("UPDATE public.accounts SET auth_epoch=auth_epoch+1 WHERE id=(SELECT account_id FROM public.sessions WHERE token_hash=?)", hash[:]).Error; err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{count, base + "1&status=all", base + "1&kind=task_box_wish"} {
		if result := call(f.reviewer, "GET", endpoint, "", 200); result["total"] != float64(0) {
			t.Fatal("失效案件仍出现在队列", result)
		}
	}
}
