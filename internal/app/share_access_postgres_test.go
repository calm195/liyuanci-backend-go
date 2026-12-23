package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

func testWhisperShareRoutes(t *testing.T, app *WhisperAPI) {
	public := &PublicContentOptions{}
	if err := app.configureWeChat("synthetic", "synthetic", public); err != nil || public.shareCodes == nil {
		t.Fatal("独立悄悄话取码未使用已有微信凭据", err)
	}
	public.AttachWhispers(app)
	router := httpapi.New(zap.NewNop(), nil)
	if err := app.Register(router); err != nil {
		t.Fatal(err)
	}
	reply := httptest.NewRecorder()
	router.ServeHTTP(reply, httptest.NewRequest("GET", "/api/v1/share-config", nil))
	if reply.Code != 200 || reply.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("独立树洞分享配置读取异常 %d %s", reply.Code, reply.Body)
	}
	for _, route := range router.Routes() {
		if strings.HasPrefix(route.Path, "/api/v1/admin/share-config") {
			t.Fatal("独立树洞误开放管理接口")
		}
	}
}

// testShareAccess 通过已挂载的真实路由验证分享人认证状态不影响公开内容的分享与取码。
func testShareAccess(t *testing.T, db *gorm.DB, router http.Handler, public *PublicContentOptions, actor, token string) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	fixture, err := os.ReadFile("testdata/hashtags.sql")
	must(err)
	must(db.Exec(string(fixture)).Error)
	const owner = "dc020043-0000-4000-8000-000000000001"
	must(db.Transaction(func(tx *gorm.DB) error {
		return public.whispers.PreassignAnonymousName(context.Background(), tx, owner)
	}))
	const id = "dc020043-0000-4000-8000-000000000011"
	const story = "dc020043-0000-4000-8000-000000000012"
	must(db.Exec("UPDATE public.wishes SET identity_mode='semi' WHERE id=?", story).Error)
	guide, attempt := uuid.NewString(), uuid.NewString()
	when := time.Now().Add(-time.Minute)
	must(db.Create(&entity.CommunityGuide{
		ID: guide, OwnerID: owner, Version: 1, Title: "作者草稿", Body: "作者草稿正文", Category: "life", Status: "published",
		ImageIDs: []string{}, UpdatedAt: when, PublicAttempt: &attempt, FirstPublishedAt: &when, RecommendationVersion: 1,
	}).Error)
	must(db.Create(&entity.CommunityGuideAttempt{
		ID: attempt, GuideID: guide, Revision: 1, Version: 1, Title: "已审标题", Body: "已审正文",
		Category: "life", Status: "approved", SubmittedAt: when, ImageIDs: []string{},
	}).Error)

	var duringCode func()
	public.wishes.SetShareCodes(whisperCodeFixture(func(_ context.Context, page, scene, env string) ([]byte, error) {
		if duringCode != nil {
			duringCode()
		}
		return []byte(page + "/" + scene + "/" + env), nil
	}))
	request := func(method, path, auth, key, body, version string, status int, out any) {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("X-Wish-Identity-Version", "2")
		req.Header.Set("X-Task-Box-Version", "1")
		if version != "" {
			req.Header.Set("X-Share-Config-Revision", "0")
			if version != "brand" {
				req.Header.Set("X-Share-Content-Version", version)
			}
		}
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		if key != "" {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", key)
		}
		reply := httptest.NewRecorder()
		router.ServeHTTP(reply, req)
		if reply.Code != status || reply.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s got=%d want=%d %s", method, path, reply.Code, status, reply.Body)
		}
		if out != nil {
			var envelope struct{ Data json.RawMessage }
			must(json.Unmarshal(reply.Body.Bytes(), &envelope))
			must(json.Unmarshal(envelope.Data, out))
		}
	}
	const suffix = "/share-code?env_version=trial"
	brandPath, guidePath, whisperPath := "/brand"+suffix, "/guides/"+guide+suffix, "/whispers/posts/"+id+suffix
	request("GET", brandPath, "", "", "", "brand", 200, nil)
	request("GET", guidePath, "", "", "", "1", 200, nil)
	request("GET", guidePath, "invalid", "", "", "1", 401, nil)
	request("GET", guidePath, token, "", "", "2", 409, nil)
	request("POST", "/share-links", "", uuid.NewString(), "{}", "", 401, nil)
	states := []string{"unverified", "pending", "rejected", "verified"}
	setState := func(state string) {
		must(db.Model(&entity.Account{}).Where("id=?", actor).Update("verification", state).Error)
	}
	checkLink := func(kind, targetID, page, boxID string) string {
		t.Helper()
		body := string(mustJSON(t, wish.ShareInput{TargetKind: kind, ID: targetID}))
		key := uuid.NewString()
		var link, replay wish.ShareLink
		request("POST", "/share-links", token, key, body, "", 201, &link)
		request("POST", "/share-links", token, key, body, "", 201, &replay)
		if link.Ref == "" || link != replay || link.MiniappRoute != "/"+page+"?ref="+link.Ref {
			t.Fatal("分享引用与目标页不符或重放时发生变化")
		}
		path := "/share-links/" + link.Ref
		for _, viewer := range []string{"", token} {
			var resolved wish.ShareTarget
			request("GET", path, viewer, "", "", "", 200, &resolved)
			if resolved.TargetKind != kind || resolved.Target.ID != targetID || resolved.Target.ContentVersion != 1 {
				t.Fatal("分享解析未命中公开目标")
			}
			if kind == "story" && (resolved.Target.IdentityMode != "semi" || resolved.Target.Author.ID != "" || resolved.Target.Author.Nickname == "") {
				t.Fatal("半匿名分享署名错误")
			}
			if boxID != "" && (resolved.Target.TaskBoxEventID != boxID || resolved.Target.TaskBoxPhase != "collecting") {
				t.Fatal("分享解析丢失任务盒期次")
			}
		}
		codePath := path + "/code?env_version=trial"
		var code wish.ShareCode
		request("GET", codePath, token, "", "", "1", 200, &code)
		if string(code.Image) != page+"/"+strings.ReplaceAll(link.Ref, "-", "")+"/trial" || code.ContentVersion != 1 {
			t.Fatal("取码未绑定公开引用或内容版本")
		}
		return codePath
	}
	const wishPage = "pages/wish-detail/index"
	var codePath string
	for _, state := range states {
		setState(state)
		request("GET", brandPath, token, "", "", "brand", 200, nil)
		request("GET", whisperPath, token, "", "", "1", 200, nil)
		var code wish.ShareCode
		request("GET", guidePath, token, "", "", "1", 200, &code)
		if string(code.Image) != "pages/guides/detail/"+strings.ReplaceAll(guide, "-", "")+"/trial" || code.PublicRevision != 1 {
			t.Fatal("攻略取码未绑定公开攻略与公开版本")
		}
		codePath = checkLink("wish", id, wishPage, "")
		checkLink("story", story, "pages/stories/index", "")
	}
	request("GET", codePath, "", "", "", "1", 401, nil)
	request("GET", codePath, token, "", "", "2", 409, nil)
	var legacy map[string]any
	request("GET", codePath, token, "", "", "", 200, &legacy)
	if len(legacy) != 1 || legacy["image_base64"] == nil {
		t.Fatal("旧版取码响应发生变化")
	}
	box := uuid.NewString()
	must(db.Exec(`INSERT INTO public.task_box_events(id,name,description,starts_at,opens_at,enabled,started,category,tag,kinds)
		VALUES(?,'合成测试','合成说明',clock_timestamp()-interval '1 day',clock_timestamp()+interval '1 day',true,true,'活动分类','#冬日','["运动"]')`, box).Error)
	must(db.Exec(`UPDATE public.wishes SET task_box_event_id=?,task_box_epoch=1,category='task_box',
		duration_days=NULL,expires_at=NULL,refresh_on_publish=false WHERE id=?`, box, id).Error)
	for _, state := range states {
		setState(state)
		codePath = checkLink("wish", id, wishPage, box)
	}

	duringCode = func() {
		must(db.Model(&entity.CommunityGuide{}).Where("id=?", guide).Update("hidden", true).Error)
	}
	request("GET", guidePath, token, "", "", "1", 404, nil)
	duringCode = nil
	must(db.Exec(`INSERT INTO public.penalties(id,account_id,level,action_kind,violation_ref,content_version,starts_at,ends_at,reason_ref)
		VALUES (?,?,'general','mute',?,1,now()-interval '1 minute',now()-interval '1 minute'+interval '168 hours',?)`,
		uuid.NewString(), actor, uuid.NewString(), uuid.NewString()).Error)
	request("GET", brandPath, token, "", "", "brand", 403, nil)
	request("GET", codePath, token, "", "", "1", 403, nil)
	request("GET", whisperPath, token, "", "", "1", 403, nil)
	request("POST", "/share-links", token, uuid.NewString(), string(mustJSON(t, wish.ShareInput{TargetKind: "wish", ID: id})), "", 403, nil)
}
