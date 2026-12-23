package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/collectionevent"
	"github.com/calm195/liyuanci-backend-go/internal/modules/moderation"
	"github.com/calm195/liyuanci-backend-go/internal/modules/studentauth"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

// TestPostgresShareConfig 使用应用库账号和实际 HTTP 路由复核草稿、发布、素材、历史和过时草稿。
func TestPostgresShareConfig(t *testing.T) {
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
	for _, kind := range []string{"crisis", "school", "ordinary_violation"} {
		id := uuid.NewString()
		must(db.Create(&entity.WordlistVersion{ID: id, Type: kind, Version: 2, Status: "published"}).Error)
		must(db.Model(&entity.WordlistHead{}).Where("kind=?", kind).Updates(map[string]any{"version": 3, "effective_id": id}).Error)
		if kind == "ordinary_violation" {
			must(db.Create(&entity.WordlistEntry{
				ID: uuid.NewString(), VersionID: id, Entry: "样例复核标记", MatchMode: "contains", Action: "hint",
			}).Error)
		}
	}
	must(moderation.InitializeBuiltin(ctx, db))
	admin := func(permissions string, super bool) string {
		t.Helper()
		id, token := uuid.NewString(), uuid.NewString()
		name := "share-" + id
		must(db.Create(&entity.AdminAccount{ID: id, LoginName: &name, PasswordHash: &name, CommunityPermissions: json.RawMessage(permissions)}).Error)
		if super {
			must(db.Create(&entity.AdminRoleBinding{AdminID: id, Role: "super_admin"}).Error)
		}
		hash := sha256.Sum256([]byte(token))
		must(db.Create(&entity.Session{ID: uuid.NewString(), TokenHash: hash[:], AdminID: &id, AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}).Error)
		return token
	}
	super := admin("[]", true)
	editor := admin(`["share_configuration"]`, false)
	reader := admin(`["share_history"]`, false)
	media := admin(`["banner_configuration"]`, false)
	cfg := command.Config{Timeout: 10 * time.Second, LockTimeout: 3 * time.Second, ReceiptTTL: time.Millisecond, MaxAttempts: 3}
	service, err := collectionevent.New(db, zap.NewNop(), cfg, collectionevent.Config{}, bytes.Repeat([]byte{96}, 32), studentauth.AuthorizeRead)
	must(err)
	service.SetShareWordlistCheck(new(moderation.ActivityTextChecker).ScanReview)
	router := gin.New()
	httpapi.RegisterCollectionEvents(router, service)
	call := func(method, path, token, key, body string, status int) json.RawMessage {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if method != http.MethodGet {
			req.Header.Set("Content-Type", "application/json")
			if key == "" {
				key = uuid.NewString()
			}
			req.Header.Set("Idempotency-Key", key)
		}
		result := httptest.NewRecorder()
		router.ServeHTTP(result, req)
		if result.Code != status || result.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s 预期 %d 实际 %d：%.240s", method, path, status, result.Code, result.Body.String())
		}
		if strings.HasPrefix(result.Header().Get("Content-Type"), "image/") {
			if result.Body.Len() == 0 {
				t.Fatal("公开图片为空")
			}
			return nil
		}
		var response struct {
			Data  json.RawMessage `json:"data"`
			Field string          `json:"field"`
		}
		must(json.Unmarshal(result.Body.Bytes(), &response))
		if status == 422 && response.Field != "slogan" {
			t.Fatal("文案命中未定位字段", response.Field)
		}
		return response.Data
	}
	const settings = "/admin/share-config"
	const image = "/share-config/images/koi?revision="
	const asset = "59a00000-0000-4000-8000-000000000002"
	get := func(path, token string, status int) json.RawMessage {
		t.Helper()
		return call("GET", path, token, "", "", status)
	}
	get(settings, "", 401)
	get(settings, media, 403)
	readOnly := get(settings, reader, 200)
	if bytes.Contains(readOnly, []byte("draft")) || bytes.Contains(readOnly, []byte("base_revision")) {
		t.Fatal("只读账号获得草稿")
	}
	var view collectionevent.AdminShareConfig
	must(json.Unmarshal(get(settings, editor, 200), &view))
	if view.Draft == nil || view.DraftVersion != 1 || view.Revision != 0 || !view.Capabilities.Edit || view.Capabilities.Assets || view.Capabilities.Publish {
		t.Fatal("编辑权限或默认版本异常", view)
	}
	draft := view.Draft
	if !bytes.Equal(mustJSON(t, draft), mustJSON(t, view.Published)) {
		t.Fatal("迁移初始草稿与默认配置不一致")
	}
	save := func(version, revision int64, extra string) string {
		return fmt.Sprintf(`{"expected_version":%d,"expected_revision":%d,"config":%s%s}`, version, revision, mustJSON(t, draft), extra)
	}
	draft.Slogan = "样例复核标记"
	call("PUT", settings+"/draft", editor, "", save(1, 0, ""), 422)
	draft.Slogan = "池畔相遇"
	draft.Hero = collectionevent.ShareHero{ImageAssetID: "koi"}
	draft.Sections[0].Enabled = false
	draft.Posters.Box = false
	call("PUT", settings+"/draft", reader, "", save(1, 0, ""), 403)
	call("PUT", settings+"/draft", editor, "", save(1, 0, ""), 403)
	create := save(1, 0, "")
	key := uuid.NewString()
	receipt := call("PUT", settings+"/draft", super, key, create, 200)
	call("PUT", settings+"/draft", super, "", create, 409)
	if bytes.Contains(get("/share-config", "", 200), []byte(draft.Slogan)) {
		t.Fatal("未发布草稿进入公开配置")
	}
	get(image+"1", "", 404)
	get(image+"1&revision=1", "", 400)
	assertReferences := func(want int) {
		t.Helper()
		detail, err := service.AssetDetails(ctx, media, asset)
		must(err)
		if len(detail.ShareReferences) != want || detail.ReferenceCount != len(detail.References)+want {
			t.Fatal("素材引用错误", detail)
		}
		if want > 0 {
			_, err = service.DeleteAsset(ctx, media, uuid.NewString(), "", asset, collectionevent.DeleteInput{ExpectedVersion: detail.Version})
			if !errors.Is(err, command.ErrConflict) {
				t.Fatal("引用素材仍可删除", err)
			}
		}
	}
	assertReferences(1)
	const publish = `{"expected_version":2,"expected_revision":0,"reason":"发布新版"}`
	call("POST", settings+"/publish", editor, "", publish, 403)
	call("POST", settings+"/publish", super, "", publish, 200)
	assertReferences(2)
	get(image+"1", "", 200)
	get(image+"2", "", 404)
	public := get("/share-config", "", 200)
	if !bytes.Contains(public, []byte(draft.Slogan)) || bytes.Contains(public, []byte(draft.Sections[0].Description)) {
		t.Fatal("已发布文案或关闭栏目投影错误", string(public))
	}
	if _, err := command.PosterSnapshot(ctx, db, "box", 1); !errors.Is(err, command.ErrPosterDisabled) {
		t.Fatal("海报开关未生效", err)
	}
	if !bytes.Equal(receipt, call("PUT", settings+"/draft", super, key, create, 200)) {
		t.Fatal("过期命令回放错误地返回了新版")
	}
	call("PUT", settings+"/draft", super, key, save(3, 1, ""), 409)
	call("POST", settings+"/publish", super, "", `{"expected_version":3,"expected_revision":1,"reason":"重复发布"}`, 409)
	draft.Hero = collectionevent.ShareHero{Builtin: "pond"}
	call("PUT", settings+"/draft", editor, "", save(3, 1, ""), 200)
	assertReferences(1)
	call("POST", settings+"/publish", super, "", `{"expected_version":4,"expected_revision":1,"reason":"更换主图"}`, 200)
	assertReferences(0)
	get(image+"1", "", 404)
	draft.Slogan = "保留未发修改"
	call("PUT", settings+"/draft", editor, "", save(5, 2, ""), 200)
	const rollback = `{"expected_version":6,"expected_revision":2,"source_revision":1,"reason":"恢复旧版"}`
	call("POST", settings+"/rollback", editor, "", rollback, 403)
	var rolled collectionevent.ShareWriteResult
	must(json.Unmarshal(call("POST", settings+"/rollback", super, "", rollback, 200), &rolled))
	if !rolled.Stale || rolled.DraftVersion != 6 || rolled.BaseRevision != 2 || rolled.Revision != 3 || rolled.SourceRevision != 1 {
		t.Fatal("回滚未保留旧基线或生成新版", rolled)
	}
	get(image+"3", "", 200)
	call("PUT", settings+"/draft", editor, "", save(6, 3, ""), 409)
	call("PUT", settings+"/draft", editor, "", save(6, 3, `,"rebase_from":2`), 200)
	call("POST", settings+"/publish", super, "", `{"expected_version":7,"expected_revision":3,"reason":"合并新版"}`, 200)
	assertReferences(0)
	_, err = service.DeleteAsset(ctx, media, uuid.NewString(), "", asset, collectionevent.DeleteInput{ExpectedVersion: 1})
	must(err)
	var page collectionevent.Page[collectionevent.ShareHistoryItem]
	must(json.Unmarshal(get(settings+"/history?limit=1", reader, 200), &page))
	if len(page.Items) != 1 || page.Items[0].Revision != 4 || page.Items[0].Restorable || page.NextCursor == "" {
		t.Fatal("发布历史倒序或游标错误", page)
	}
	next := settings + "/history?cursor=" + page.NextCursor
	get(next, editor, 400)
	get(next, reader, 200)
	var historical collectionevent.ShareHistoryItem
	must(json.Unmarshal(get(settings+"/history/1", reader, 200), &historical))
	if historical.Restorable || historical.AssetValid || historical.Reason != "发布新版" {
		t.Fatal("历史素材失效状态错误", historical)
	}
	call("POST", settings+"/rollback", super, "", `{"expected_version":8,"expected_revision":4,"source_revision":1,"reason":"图片已失效"}`, 409)
	if db.Exec("UPDATE public.share_config_releases SET config='{}' WHERE false").Error == nil {
		t.Fatal("应用账号仍有更新历史权限")
	}
}
