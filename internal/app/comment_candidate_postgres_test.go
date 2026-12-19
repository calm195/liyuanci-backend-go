package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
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
	"github.com/calm195/liyuanci-backend-go/internal/modules/chat"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/privacy"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

// 只有合成昵称命中，短候选的字数与原命中 UTF-16 范围刻意不同。
const candidateSource = "🌞合成复核"
const candidateMasked = "🌞同学"

type candidateAvatarSigner struct{ fail bool }

func (s candidateAvatarSigner) AvatarURL(_ context.Context, key string) (string, error) {
	if s.fail {
		return "", command.ErrUnavailable
	}
	return "https://media.example.test/" + key + "?signature=synthetic", nil
}

type candidateAdapter struct{ publishingFixtureAdapter }

func (candidateAdapter) Load(context.Context) (whisper.CatalogSnapshot, error) {
	version := int64(1)
	return whisper.CatalogSnapshot{Grades: whisper.Dictionary{Version: &version, Items: []whisper.Item{{Code: "g1", Label: "合成年级"}}}}, nil
}

func (a candidateAdapter) Analyze(ctx context.Context, in wish.Content) (moderation.Assessment, error) {
	if in.Body == candidateSource {
		in.Body = candidateMasked
	}
	return a.publishingFixtureAdapter.Analyze(ctx, in)
}

func (a candidateAdapter) AnalyzeWhisper(ctx context.Context, kind, body string, identity whisper.IdentityInput) (moderation.WhisperAssessment, error) {
	if body == candidateSource {
		body = candidateMasked
	}
	return a.publishingFixtureAdapter.AnalyzeWhisper(ctx, kind, body, identity)
}

// TestPostgresCommentCandidate 从学生提交到人工终审全程走真实数据库，管理员通过 HTTP 验证字段和原键重放。
func TestPostgresCommentCandidate(t *testing.T) {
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
	cfg := command.Config{Timeout: 8 * time.Second, LockTimeout: time.Second, ReceiptTTL: time.Hour, MaxAttempts: 3}
	actor := func(role string) string {
		t.Helper()
		id, token := uuid.NewString(), uuid.NewString()
		hash := sha256.Sum256([]byte(token))
		session := entity.Session{ID: uuid.NewString(), TokenHash: hash[:], AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}
		if role == "" {
			must(db.Create(&entity.Account{ID: id, Nickname: candidateSource, Verification: "verified", IdentityTags: json.RawMessage(`{"campus":"wushan"}`)}).Error)
			session.AccountID = &id
		} else {
			credential := "synthetic-publishing-" + id
			must(db.Create(&entity.AdminAccount{ID: id, CredentialRef: &credential}).Error)
			must(db.Create(&entity.AdminRoleBinding{AdminID: id, Role: role}).Error)
			session.AdminID = &id
		}
		must(db.Create(&session).Error)
		return token
	}

	admin, reviewer, other := actor("super_admin"), actor("review_operator"), actor("review_operator")
	author, reader := actor(""), actor("")
	codec, err := securedata.New(local.Keys{Key: bytes.Repeat([]byte{71}, 32), Logger: log}, log)
	must(err)
	wishes, err := wish.NewService(db, log, codec, nil, wish.ServiceConfig{Command: cfg, ReceiptKey: bytes.Repeat([]byte{72}, 32)})
	must(err)
	adapter := candidateAdapter{}
	whispers, err := whisper.NewService(db, log, codec, adapter, adapter, moderation.WhisperReviewSink{Logger: log}, whisper.Config{
		Command: cfg, Enabled: true, ReceiptKey: bytes.Repeat([]byte{73}, 32), CursorKey: bytes.Repeat([]byte{74}, 32),
	})
	must(err)
	wishes.SetCommentIdentities(whispers)
	t.Run("本人身份预览复用唯一数据库连接", func(t *testing.T) {
		pool, e := db.DB()
		if e != nil {
			t.Fatal(e)
		}
		previous := pool.Stats().MaxOpenConnections
		pool.SetMaxOpenConns(1)
		defer pool.SetMaxOpenConns(previous)
		catalog := runtimeCatalog{cfg: RuntimeSettings{ResourcesFile: "../../configs/resources.yaml"}, db: db}
		scoped, e := whisper.NewService(db, log, codec, catalog, adapter, nil, whisper.Config{
			Command: cfg, Enabled: true, ReceiptKey: bytes.Repeat([]byte{73}, 32), CursorKey: bytes.Repeat([]byte{74}, 32),
		})
		if e != nil {
			t.Fatal(e)
		}
		wishes.SetCommentIdentities(scoped)
		defer wishes.SetCommentIdentities(whispers)
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		out, e := wishes.CommentIdentities(readCtx, author, "", false)
		if e != nil {
			t.Fatal(e)
		}
		fields, ok := out.(map[string]any)
		if !ok || !reflect.DeepEqual(fields["semi"], map[string]any{"state": "ready"}) {
			t.Fatal("单连接下应能读取本人有效资料候选")
		}
	})
	review, err := moderation.New(db, log, codec, moderation.Config{Command: cfg, CursorKey: bytes.Repeat([]byte{75}, 32), MaxEntries: 50})
	must(err)
	for _, kind := range []string{"crisis", "school", "ordinary_violation"} {
		word := "合成" + kind
		if kind == "ordinary_violation" {
			word = "合成复核"
		}
		wordlist, e := review.CreateWordlist(ctx, admin, uuid.NewString(), "", moderation.WordlistInput{
			Kind: kind, Entries: []string{word}, ExpectedVersion: 1,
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
	apply := func(t *testing.T, process func(context.Context) (durable.Consumption, error)) {
		t.Helper()
		out, e := process(ctx)
		if e != nil || !out.Applied {
			t.Fatalf("异步审核未完成：%+v %v", out, e)
		}
	}

	router := httpapi.New(log, nil)
	router.Use(httpapi.CommentExperience(nil, func() httpapi.CommentSwitches {
		return httpapi.CommentSwitches{Wish: true, Whisper: true}
	}))
	httpapi.RegisterCommentIdentities(router, wishes)
	httpapi.RegisterWishComments(router, wishes)
	must(httpapi.RegisterWhisperInteractions(router, whispers))
	must(httpapi.RegisterModeration(router, review))
	must(httpapi.RegisterWhisperGovernance(router, review, review, review, &privacy.Service{}))
	wishInput := wish.ContentInput{Category: "help", Campus: "wushan", Body: "希望一起读书"}
	postInput := whisper.ContentInput{Body: "今天读了一本书", Identity: whisper.IdentityInput{Mode: "anonymous"}}
	wishDraft, err := wishes.Create(ctx, author, "wish-draft", "", wishInput)
	must(err)
	postDraft, err := whispers.CreatePost(ctx, author, uuid.NewString(), "", postInput)
	must(err)
	_, err = wishes.SubmitForPublication(ctx, author, "wish-submit", "", wishDraft.ID, wishDraft.Version, wishDraft.ContentVersion)
	must(err)
	_, err = whispers.ChangePost(ctx, author, uuid.NewString(), "", postDraft.ID, "submit", whisper.PostInput{ExpectedVersion: postDraft.Version})
	must(err)

	apply(t, wishWorker.ProcessNext)
	apply(t, whisperWorker.ProcessNext)
	dictionaryVersion := int64(1)
	identity := whisper.IdentityInput{Mode: "semi", Tags: &whisper.Tags{Campus: "wushan"}, DictionaryVersion: &dictionaryVersion}
	saveCtx := command.WithCommentSave(ctx, false)
	history := historyReaderForTest(t, db, cfg, wishes, whispers)
	assertScanning := func(t *testing.T, id, body string, version, parentVersion int64) {
		t.Helper()
		item := history(t, reader, "whisper", id)
		if item.Status != "pending" || item.Body != body || item.Target == nil || item.Target.ID != postDraft.ID ||
			item.Target.ContentVersion != version || !slices.Contains(item.AllowedActions, "edit") ||
			!slices.Contains(item.AllowedActions, "withdraw") || slices.Contains(item.AllowedActions, "locate") {
			t.Fatal("扫描中暖评的本人正文、版本或可用动作不符", item.Status, item.AllowedActions)
		}
		assertCandidateVisibility(t, whispers.CommentLocation, whispers.CommentThread, postDraft.ID, id, reader, author, "pending", version, parentVersion)
	}
	var publishedWishComment string
	for _, kind := range []string{"wish_comment", "whisper_comment"} {
		for _, decision := range []string{"approved", "rejected"} {
			t.Run(kind+"/"+decision, func(t *testing.T) {
				var id string
				var checkVisibility func(string)
				path := "/api/v1/admin/moderation-tasks/"
				body := "推荐读书" + decision
				if kind == "wish_comment" {
					w, e := wishes.Detail(ctx, reader, "", wishDraft.ID)
					if e != nil {
						t.Fatal(e)
					}
					row, e := wishes.SaveComment(saveCtx, reader, uuid.NewString(), "", w.ID, "", wish.CommentInput{
						Identity: &identity, ExpectedProfileVersion: 1, Body: body, ExpectedPostVersion: w.Version, ExpectedCommentsEpoch: w.CommentsEpoch,
					})
					if e != nil {
						t.Fatal(e)
					}
					id = row.ID
					checkVisibility = func(state string) {
						assertCandidateVisibility(t, wishes.CommentLocation, wishes.CommentThread, w.ID, id, reader, author, state, row.AcceptedContentVersion, w.ContentVersion)
					}
					apply(t, wishWorker.ProcessNext)
				} else {
					path = "/api/v1/admin/whispers/reviews/"
					value, e := whispers.GetPost(ctx, reader, "", postDraft.ID, false)
					if e != nil {
						t.Fatal(e)
					}
					p := value.(whisper.PublicPost)
					row, e := whispers.SaveComment(saveCtx, reader, uuid.NewString(), "", p.ID, "", whisper.CommentInput{
						ContentInput:           whisper.ContentInput{Identity: identity, Body: body},
						ExpectedProfileVersion: 1, ExpectedPostVersion: p.Version, ExpectedCommentsEpoch: p.CommentsEpoch,
					})
					if e != nil {
						t.Fatal(e)
					}
					id = row.ID
					checkVisibility = func(state string) {
						assertCandidateVisibility(t, whispers.CommentLocation, whispers.CommentThread, p.ID, id, reader, author, state, row.AcceptedContentVersion, p.ContentVersion)
					}
					assertScanning(t, id, body, row.AcceptedContentVersion, p.ContentVersion)
					apply(t, whisperWorker.ProcessNext)
				}
				load := func() entity.ModerationTask {
					t.Helper()
					var task entity.ModerationTask
					if e := db.Table("public.moderation_tasks AS t").Select("t.*").
						Joins("JOIN public.content_registry c ON c.id=t.content_id").
						Where("c.kind=? AND c.entity_id=?", kind, id).Order("t.content_version DESC").Take(&task).Error; e != nil {
						t.Fatal(e)
					}
					return task
				}
				task := load()
				if task.Status != "human_required" {
					t.Fatalf("署名命中未进入人工审核，实际为 %s", task.Status)
				}
				checkVisibility("pending")
				testCandidateDecision(t, router, path+task.ID, reviewer, other, body, decision, task, load)
				var notices []entity.Notification
				if e := db.Where("target_ref=? AND type=?", id, kind+"_rejected").Find(&notices).Error; e != nil {
					t.Fatal(e)
				}
				if decision == "approved" {
					checkVisibility("visible")
					if kind == "wish_comment" {
						publishedWishComment = id
					}
					if len(notices) != 0 {
						t.Fatal("审核通过不应触发驳回通知")
					}
				} else {
					checkVisibility("closed")
					hash := sha256.Sum256([]byte(reader))
					var account string
					if e := db.Model(&entity.Session{}).Where("token_hash=?", hash[:]).Pluck("account_id", &account).Error; e != nil {
						t.Fatal(e)
					}
					if len(notices) != 1 || notices[0].RecipientID != account {
						t.Fatal("原决定重放后应仅有一条本人驳回通知")
					}
					body = "再次提交"
					if kind == "wish_comment" {
						record, e := wishes.GetComment(saveCtx, reader, "", id)
						if e != nil {
							t.Fatal(e)
						}
						w, e := wishes.Detail(ctx, reader, "", wishDraft.ID)
						if e != nil {
							t.Fatal(e)
						}
						_, e = wishes.SaveComment(saveCtx, reader, uuid.NewString(), "", "", id, wish.CommentInput{Body: body, Identity: &identity, ExpectedVersion: record.Version, ExpectedProfileVersion: 1, ExpectedPostVersion: w.Version, ExpectedCommentsEpoch: w.CommentsEpoch})
						if e != nil {
							t.Fatal(e)
						}
						apply(t, wishWorker.ProcessNext)
					} else {
						record, e := whispers.GetComment(saveCtx, reader, "", id)
						if e != nil {
							t.Fatal(e)
						}
						v, e := whispers.GetPost(ctx, reader, "", postDraft.ID, false)
						if e != nil {
							t.Fatal(e)
						}
						p := v.(whisper.PublicPost)
						_, e = whispers.SaveComment(saveCtx, reader, uuid.NewString(), "", "", id, whisper.CommentInput{ContentInput: whisper.ContentInput{Body: body, Identity: identity}, ExpectedVersion: record.Version, ExpectedProfileVersion: 1, ExpectedPostVersion: p.Version, ExpectedCommentsEpoch: p.CommentsEpoch})
						if e != nil {
							t.Fatal(e)
						}
						assertScanning(t, id, body, 2, p.ContentVersion)
						apply(t, whisperWorker.ProcessNext)
					}
					second := load()
					if second.ContentVersion != 2 || second.ID == task.ID {
						t.Fatal("改稿应生成独立审核任务")
					}
					testCandidateDecision(t, router, path+second.ID, reviewer, other, body, decision, second, load)
					if e := db.Where("target_ref=? AND type=? AND recipient_id=?", id, kind+"_rejected", account).Find(&notices).Error; e != nil || len(notices) != 2 {
						t.Fatal("改稿两次驳回应各有且仅有一条通知", e)
					}

				}
			})
		}
	}
	t.Run("同秒五源本人历史", func(t *testing.T) {
		exerciseCommentHistory(t, db, codec, cfg, wishes, whispers, reader)
	})
	t.Run("拒绝通知只给当事人且不附带私有内容", func(t *testing.T) {
		messages, e := chat.New(db, log, codec, chat.Config{Command: cfg, Key: bytes.Repeat([]byte{76}, 32), MaxBodyBytes: 1000})
		if e != nil {
			t.Fatal(e)
		}
		list, e := messages.Notifications(ctx, reader, "", chat.Query{Limit: 30})
		if e != nil {
			t.Fatal(e)
		}
		seen := map[string]int{}
		for _, notice := range list.Items {
			if notice.Kind != "wish_comment_rejected" && notice.Kind != "whisper_comment_rejected" {
				continue
			}
			seen[notice.Kind]++
			if notice.TargetKind != nil || notice.TargetRef != nil || notice.CommentID != nil || !strings.Contains(notice.Notice, "审核未通过") || strings.Contains(notice.Notice, candidateSource) {
				t.Fatal("拒绝通知不应泄漏正文、署名或目标")
			}
			if _, e = messages.ReadNotification(ctx, author, uuid.NewString(), "", notice.ID, notice.Version); !errors.Is(e, command.ErrNotFound) {
				t.Fatal("其他人不可标记已读", e)
			}
			if _, e = messages.ReadNotification(ctx, reader, uuid.NewString(), "", notice.ID, notice.Version); e != nil {
				t.Fatal(e)
			}
		}
		if seen["wish_comment_rejected"] != 2 || seen["whisper_comment_rejected"] != 2 {
			t.Fatal("驳回通知未正确送达")
		}
	})
	t.Run("历史在审暖评缺少处理凭据须先由工作进程核验", func(t *testing.T) {
		data, e := whispers.GetPost(ctx, reader, "", postDraft.ID, false)
		if e != nil {
			t.Fatal(e)
		}
		p := data.(whisper.PublicPost)
		queued, e := whispers.SaveComment(ctx, reader, uuid.NewString(), "", p.ID, "", whisper.CommentInput{ContentInput: whisper.ContentInput{Body: "旧协议评论", Identity: identity}, ExpectedPostVersion: p.Version, ExpectedCommentsEpoch: p.CommentsEpoch})
		if e != nil {
			t.Fatal(e)
		}
		apply(t, whisperWorker.ProcessNext)
		var version entity.WhisperCommentVersion
		if e = db.Where("comment_id=?", queued.ID).Take(&version).Error; e != nil {
			t.Fatal(e)
		}
		var scan entity.ModerationScan
		if e = db.Where("task_id=?", version.ReviewTaskID).Take(&scan).Error; e != nil {
			t.Fatal(e)
		}
		var env securedata.Envelope
		if e = json.Unmarshal(scan.ProjectionCipher, &env); e != nil {
			t.Fatal(e)
		}
		binding := securedata.Binding{Purpose: "whisper_moderation_projection", ObjectID: scan.TaskID, Version: 1}
		plain, e := codec.Decrypt(ctx, binding, env)
		if e != nil {
			t.Fatal(e)
		}
		defer clear(plain)
		var assessment moderation.WhisperAssessment
		if e = json.Unmarshal(plain, &assessment); e != nil {
			t.Fatal(e)
		}
		assessment.NicknameProof = nil
		env, e = codec.Encrypt(ctx, binding, mustJSON(t, assessment))
		if e != nil {
			t.Fatal(e)
		}
		if e = db.Model(&scan).Where("task_id=?", scan.TaskID).Update("projection_cipher", json.RawMessage(mustJSON(t, env))).Error; e != nil {
			t.Fatal(e)
		}
		detail, e := review.WhisperReview(saveCtx, reviewer, "", scan.TaskID)
		if e != nil || detail.CandidateToken != "" || detail.ProfileNickname != "" || detail.ProcessingStatus != "unavailable" {
			t.Fatal("不得直接信任旧候选", e)
		}
		if e = whisperWorker.Maintain(ctx); e != nil {
			t.Fatal(e)
		}
		detail, e = review.WhisperReview(saveCtx, reviewer, "", scan.TaskID)
		if e != nil || detail.ProcessingStatus != "ready" || detail.CandidateToken == "" || detail.ProfileNickname != candidateMasked {
			t.Fatal("补做处理后应可核对候选", e)
		}
	})
	t.Run("头像仅取当前有效安装且签名失败降级", func(t *testing.T) {
		hash := sha256.Sum256([]byte(reader))
		var account string
		if e := db.Model(&entity.Session{}).Where("token_hash=?", hash[:]).Pluck("account_id", &account).Error; e != nil {
			t.Fatal(e)
		}
		signed := contentquery.WithAvatarSigner(saveCtx, candidateAvatarSigner{})
		if contentquery.CommentAvatar(signed, db, account, true) != "" {
			t.Fatal("尚未安装头像")
		}
		for range 2 {
			now := time.Now()
			id := uuid.NewString()
			avatar := entity.AccountAvatar{ID: id, OwnerID: &account, ObjectKey: "avatars/" + id + ".png", ObjectVersion: "sha256:" + strings.Repeat("a", 64), InstalledAt: &now, RemovableAfter: now.Add(time.Hour), ByteSize: 100}
			if e := db.Create(&avatar).Error; e != nil {
				t.Fatal(e)
			}
			if e := db.Model(&entity.Account{}).Where("id=?", account).Update("avatar_id", id).Error; e != nil {
				t.Fatal(e)
			}
			if !strings.Contains(contentquery.CommentAvatar(signed, db, account, true), avatar.ObjectKey) {
				t.Fatal("未使用当前头像")
			}
			if contentquery.CommentAvatar(signed, db, account, false) != "" || contentquery.CommentAvatar(contentquery.WithAvatarSigner(ctx, candidateAvatarSigner{}), db, account, true) != "" || contentquery.CommentAvatar(contentquery.WithAvatarSigner(saveCtx, candidateAvatarSigner{fail: true}), db, account, true) != "" {
				t.Fatal("旧发言、旧客户端或签名失败应省略图片")
			}
		}
	})
	t.Run("未认证账号只能开关本人已有标签", func(t *testing.T) {
		student := actor("")
		hash := sha256.Sum256([]byte(student))
		setTags := func(tags string) {
			t.Helper()
			if e := db.Exec("UPDATE public.accounts SET verification='unverified',identity_tags=?::jsonb WHERE id=(SELECT account_id FROM public.sessions WHERE token_hash=?)", tags, hash[:]).Error; e != nil {
				t.Fatal(e)
			}
		}
		request := func(method, path, key string, input any, want int, probe bool) map[string]any {
			t.Helper()
			raw, e := json.Marshal(input)
			if e != nil {
				t.Fatal(e)
			}
			req := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+student)
			req.Header.Set("X-Comment-Experience-Version", "1")
			req.Header.Set("X-Whisper-Anonymous-Name-Version", "1")
			if key != "" {
				req.Header.Set("Idempotency-Key", key)
			}
			if probe {
				req.Header.Set("X-Comment-Reconcile", "1")
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != want {
				t.Fatalf("%s %s 得到 %d，预期 %d，%s", method, path, rec.Code, want, rec.Body.String())
			}
			var envelope struct{ Data map[string]any }
			if e = json.Unmarshal(rec.Body.Bytes(), &envelope); e != nil {
				t.Fatal(e)
			}
			return envelope.Data
		}
		setTags(`{"gender":"undisclosed"}`)
		empty := request("GET", "/me/comment-identities", "", nil, 200, false)
		if empty["semi"].(map[string]any)["state"] != "unavailable" || len(empty["profile_tags"].(map[string]any)) != 0 {
			t.Fatal("无有效资料仍可启用半匿名")
		}
		setTags(`{"campus":"wushan","gender":"male"}`)
		ready := request("GET", "/me/comment-identities", "", nil, 200, false)
		if ready["semi"].(map[string]any)["state"] != "ready" {
			t.Fatal("有本人资料应能启用半匿名")
		}
		w, e := wishes.Detail(ctx, student, "", wishDraft.ID)
		if e != nil {
			t.Fatal(e)
		}
		v, e := whispers.GetPost(ctx, student, "", postDraft.ID, false)
		if e != nil {
			t.Fatal(e)
		}
		p := v.(whisper.PublicPost)
		for _, op := range []struct {
			path           string
			version, epoch int64
		}{
			{"/wishes/" + w.ID + "/comments", w.Version, w.CommentsEpoch},
			{"/whispers/posts/" + p.ID + "/comments", p.Version, p.CommentsEpoch},
		} {
			in := map[string]any{"expected_profile_version": ready["profile_version"], "expected_post_version": op.version, "expected_comments_epoch": op.epoch, "identity": identity, "body": "合成资料开关"}
			forged := identity
			forged.Tags = &whisper.Tags{Campus: "university_town"}
			in["identity"] = forged
			request("POST", op.path, uuid.NewString(), in, 400, false)
			in["identity"] = identity
			key := uuid.NewString()
			probe := map[string]any{"original_request": in}
			sealed := request("POST", op.path, key, probe, 200, true)
			if sealed["command_outcome"] != "not_accepted" {
				t.Fatal("空回执应被封闭")
			}
			late := request("POST", op.path, key, in, 200, false)
			if late["command_outcome"] != "not_accepted" {
				t.Fatal("迟到请求不应生效")
			}
			key = uuid.NewString()
			saved := request("POST", op.path, key, in, 202, false)
			replay := request("POST", op.path, key, probe, 202, true)
			if saved["id"] == nil || replay["id"] != saved["id"] || replay["accepted_content_version"] != float64(1) {
				t.Fatal("核实未返回同一回执")
			}
		}
	})
	t.Run("关评保留公开评论和定位但停止写入", func(t *testing.T) {
		w, err := wishes.Detail(ctx, reader, "", wishDraft.ID)
		if err != nil {
			t.Fatal(err)
		}
		closed, err := wishes.SetComments(ctx, author, uuid.NewString(), "", w.ID, w.Version, false)
		if err != nil || closed.CommentsOpen {
			t.Fatal("关评失败", err)
		}
		item := history(t, reader, "wish", publishedWishComment)
		if item.Status != "published" || item.Body == "" || item.Target == nil || item.Target.ID != w.ID ||
			!slices.Contains(item.AllowedActions, "locate") || slices.Contains(item.AllowedActions, "edit") {
			t.Fatal("关评后应可定位但不可编辑", item.Status, item.AllowedActions)
		}
		assertCandidateVisibility(t, wishes.CommentLocation, wishes.CommentThread, w.ID, item.ID, reader, author, "visible", item.Target.ContentVersion, w.ContentVersion)
		in := wish.CommentInput{
			Body: "关闭后尝试发言", Identity: &identity, ExpectedProfileVersion: 1,
			ExpectedPostVersion: closed.Version, ExpectedCommentsEpoch: closed.CommentsEpoch,
		}
		if _, err = wishes.SaveComment(saveCtx, reader, uuid.NewString(), "", w.ID, "", in); !errors.Is(err, command.ErrBlockedInteraction) {
			t.Fatal("关评后不应允许新增评论", err)
		}
		in.ExpectedVersion = item.Version
		if _, err = wishes.SaveComment(saveCtx, reader, uuid.NewString(), "", "", item.ID, in); !errors.Is(err, command.ErrBlockedInteraction) {
			t.Fatal("关评后不应允许编辑", err)
		}
		if _, err = wishes.Withdraw(ctx, author, uuid.NewString(), "", w.ID, closed.Version); err != nil {
			t.Fatal(err)
		}
		item = history(t, reader, "wish", publishedWishComment)
		if item.Status != "unavailable" || item.Body != "" || item.Target != nil || slices.Contains(item.AllowedActions, "locate") {
			t.Fatal("下架后仍能读取或定位原评论")
		}
	})
}

func testCandidateDecision(t *testing.T, router http.Handler, path, reviewer, other, body, decision string, task entity.ModerationTask, load func() entity.ModerationTask) {
	t.Helper()
	request := func(token, key string, versioned bool, input map[string]any, ok bool) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if input != nil {
			req = httptest.NewRequest(http.MethodPost, path+"/decision", bytes.NewReader(mustJSON(t, input)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", key)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if versioned {
			req.Header.Set("X-Comment-Experience-Version", "1")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if !ok {
			if rec.Code < 400 || rec.Code >= 500 {
				t.Fatalf("失效决定应被拒绝，得到 HTTP %d", rec.Code)
			}
			return nil
		}
		var result struct {
			Data map[string]any `json:"data"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Data == nil {
			t.Fatalf("%s 未返回有效结果，HTTP %d", req.Method, rec.Code)
		}
		return result.Data
	}
	old := request(reviewer, "", false, nil, true)
	if old["candidate_token"] != nil || old["profile_nickname"] != nil {
		t.Fatal("旧端详情获得了不支持的署名候选或凭据")
	}
	detail := request(reviewer, "", true, nil, true)
	proof, _ := detail["candidate_token"].(string)
	if detail["requires_nickname_review"] != true || detail["processing_status"] != "ready" || detail["nickname_result"] != "masked" || detail["profile_nickname"] != candidateMasked || detail["body"] != body || proof == "" {
		t.Fatal("未按审核快照返回独立处理后的署名、原正文及凭据")
	}
	var evidence moderation.WordlistEvidence
	if json.Unmarshal(mustJSON(t, detail["wordlist_evidence"]), &evidence) != nil || len(evidence.Matches) != 1 || evidence.Matches[0].Field != "nickname" || evidence.Matches[0].Start != 2 || evidence.Matches[0].End != 6 {
		t.Fatal("命中应标注原署名 UTF-16 范围 [2,6)")
	}
	payload := map[string]any{"decision": decision, "expected_version": task.Version, "expected_content_version": task.ContentVersion, "candidate_token": proof}
	if decision == "rejected" {
		payload["reason"] = "请检查署名"
		payload["revision_suggestion"] = "请修改署名后再提交"
	}
	legacy := maps.Clone(payload)
	delete(legacy, "candidate_token")
	if detail["kind"] == "wish_comment" {
		delete(legacy, "expected_content_version")
	}
	request(reviewer, uuid.NewString(), false, legacy, false)
	request(reviewer, uuid.NewString(), false, payload, false)
	request(other, uuid.NewString(), true, payload, false)
	for name, wrong := range map[string]any{"expected_version": task.Version + 1, "expected_content_version": task.ContentVersion + 1, "candidate_token": proof + "x"} {
		bad := maps.Clone(payload)
		delete(bad, name)
		request(reviewer, uuid.NewString(), true, bad, false)
		bad[name] = wrong
		request(reviewer, uuid.NewString(), true, bad, false)
	}
	if state := load(); state.Status != task.Status || state.Version != task.Version {
		t.Fatal("拒绝请求修改了审核任务")
	}
	key := uuid.NewString()
	receipt := request(reviewer, key, true, payload, true)
	if receipt["content_decision"] != decision || receipt["version"] != float64(task.Version+1) {
		t.Fatal("决定回执或版本不一致")
	}
	if !reflect.DeepEqual(receipt, request(reviewer, key, true, payload, true)) {
		t.Fatal("同键核实未返回原决定回执")
	}
	payload["candidate_token"] = proof + "x"
	request(reviewer, key, true, payload, false)
	if state := load(); state.Status != decision || state.Version != task.Version+1 {
		t.Fatal("决定未落库或原键重放重复执行")
	}
}

// 本人按受理版本定位，另一名读者按公开楼层读取。未公开和错版不能泄漏正文或候选。
func assertCandidateVisibility[T any](t *testing.T,
	locate func(context.Context, string, string, string, string) (contentquery.CommentLocation[T], error),
	thread func(context.Context, string, string, string, string) (contentquery.CommentThread[T], error),
	parentID, id, owner, viewer, state string, accepted, parentVersion int64,
) {
	t.Helper()
	ctx := command.WithCommentExperience(context.Background())
	if accepted < 1 || parentVersion < 1 {
		t.Fatal("受理版本或父帖正文版本缺失")
	}
	stale, err := locate(contentquery.WithExpectedCommentVersion(ctx, accepted+1), owner, "", parentID, id)
	if err != nil || string(mustJSON(t, stale)) != `{"state":"closed"}` {
		t.Fatalf("错版应仅返回 closed，状态 %s，错误 %v", stale.State, err)
	}
	current, err := locate(contentquery.WithExpectedCommentVersion(ctx, accepted), owner, "", parentID, id)
	if err != nil || current.State != state {
		t.Fatalf("本人定位应为 %s，得到 %s，错误 %v", state, current.State, err)
	}
	page, err := thread(ctx, viewer, "", parentID, id)
	if state != "visible" {
		if current.Root != nil || current.ParentContentVersion != 0 || !errors.Is(err, command.ErrNotFound) {
			t.Fatalf("未公开评论不应返回楼层，错误 %v", err)
		}
		return
	}
	if err != nil || current.Root == nil || current.TargetID != id || current.ParentContentVersion != parentVersion || page.ParentContentVersion != parentVersion || len(page.Replies) != 0 {
		t.Fatalf("已公开定位与楼层应绑定同一父帖正文版本，错误 %v", err)
	}
	for _, root := range []T{*current.Root, page.Root} {
		raw := mustJSON(t, root)
		var item struct {
			ID             string `json:"id"`
			ContentVersion int64  `json:"content_version"`
			Identity       struct {
				Label string `json:"label"`
			} `json:"identity"`
		}
		if json.Unmarshal(raw, &item) != nil || item.ID != id || item.ContentVersion != accepted || item.Identity.Label != candidateMasked {
			t.Fatal("定位及楼层应使用同版获批的署名")
		}
		for _, field := range []string{candidateSource, "candidate_token", "nickname_result", "processing_status", "wordlist_evidence", "accepted_content_version"} {
			if bytes.Contains(raw, []byte(field)) {
				t.Fatal("公开行包含不应披露的审核字段或原署名")
			}
		}
	}
}
