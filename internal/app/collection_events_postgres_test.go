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
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/collectionevent"
	"github.com/calm195/liyuanci-backend-go/internal/modules/studentauth"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

func testHeroCropHTTP(t *testing.T, db *gorm.DB, service *collectionevent.Service, token string) {
	t.Helper()
	ctx := context.Background()
	require := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	initial, err := service.HomeHero(ctx, token, true)
	require(err)
	router := gin.New()
	httpapi.RegisterCollectionEvents(router, service)
	const endpoint = "/api/v1/admin/home/hero"
	call := func(raw, key string, status int) collectionevent.Hero {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut, endpoint, strings.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Idempotency-Key", key)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("取景请求返回 %d，预期 %d：%s", res.Code, status, res.Body)
		}
		var envelope struct {
			Data collectionevent.Hero `json:"data"`
		}
		require(json.Unmarshal(res.Body.Bytes(), &envelope))
		return envelope.Data
	}
	heroAudits := func() int64 {
		t.Helper()
		var count int64
		require(db.Model(&entity.CollectionConfigurationAction{}).Where("target_kind=?", "hero").Count(&count).Error)
		return count
	}
	audits := heroAudits()
	custom := func(version int64) string {
		return fmt.Sprintf(`{"mode":"custom","image_asset_id":"home-hero-original","kicker":"活动","title":"取景","subtitle":"手动裁切","expected_version":%d`, version)
	}
	invalid := []string{
		`null`,
		`[]`,
		`{"scale":2}`,
		`{"x":null,"y":0,"scale":2}`,
		`{"x":32,"x":56,"y":0,"scale":2}`,
		`{"X":0,"y":0,"scale":2}`,
		`{"x":0,"y":0,"scale":2,"extra":0}`,
		`{"x":"0","y":0,"scale":2}`,
		`{"x":101,"y":0,"scale":2}`,
		`{"x":0,"y":0,"scale":3.01}`,
	}
	expectNoWrite := func(raw string) {
		t.Helper()
		key := uuid.NewString()
		call(raw, key, http.StatusBadRequest)
		hash := sha256.Sum256([]byte(key))
		var count int64
		require(db.Model(&entity.CommandReceipt{}).Where("command_kind=? AND key_hash=?", "PUT "+endpoint, hash[:]).Count(&count).Error)
		if count != 0 {
			t.Fatal("无效取景生成了成功回执")
		}
	}
	for _, crop := range invalid {
		expectNoWrite(custom(initial.Version) + `,"crop":` + crop + "}")
	}
	expectNoWrite(fmt.Sprintf(`{"mode":"default","expected_version":%d,"crop":{"x":0,"y":100,"scale":1}}`, initial.Version))
	unchanged, err := service.HomeHero(ctx, token, true)
	require(err)
	if unchanged != initial || heroAudits() != audits {
		t.Fatal("无效取景改变了首图或审计", initial, unchanged)
	}
	legacy := call(custom(initial.Version)+"}", uuid.NewString(), http.StatusOK)
	if legacy.Version != initial.Version+1 || legacy.Crop != (collectionevent.HeroCrop{X: 50, Y: 50, Scale: 1}) {
		t.Fatal("旧请求未继续采用居中取景", legacy)
	}
	key := uuid.NewString()
	configured := call(custom(legacy.Version)+`,"crop":{"x":0,"y":100,"scale":3}}`, key, http.StatusOK)
	replayed := call(custom(legacy.Version)+`,"crop":{"scale":3,"y":100,"x":0}}`, key, http.StatusOK)
	if configured.Crop != (collectionevent.HeroCrop{X: 0, Y: 100, Scale: 3}) || replayed != configured || heroAudits() != audits+2 {
		t.Fatal("合法端点取景或有效回放异常", configured, replayed)
	}
}

// TestPostgresCollectionEvents 验证实际命令事务、岗位目录和停收后的原回执。
func TestPostgresCollectionEvents(t *testing.T) {
	dsn := testconfig.Value("whisper_text_test_dsn")
	if dsn == "" {
		t.Skip("需隔离 PostgreSQL，由 make integration 启用")
	}
	db, appDSN, _ := applicationDatabase(t, dsn)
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
	createActor := func(role string, permissions []byte) string {
		t.Helper()
		id, token := uuid.NewString(), uuid.NewString()
		hash := sha256.Sum256([]byte(token))
		session := entity.Session{ID: uuid.NewString(), TokenHash: hash[:], AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}
		if role == "" && permissions == nil {
			must(db.Create(&entity.Account{ID: id, Nickname: "投稿人", Verification: "unverified"}).Error)
			session.AccountID = &id
			students[token] = id
		} else {
			credential := "collection-test-" + id
			must(db.Create(&entity.AdminAccount{ID: id, LoginName: &credential, PasswordHash: &credential, CommunityPermissions: permissions}).Error)
			if role != "" {
				must(db.Create(&entity.AdminRoleBinding{AdminID: id, Role: role}).Error)
			}
			session.AdminID = &id
		}
		must(db.Create(&session).Error)
		return token
	}
	author, outsider := createActor("", nil), createActor("", nil)
	activities := createActor("", []byte(`["activity_configuration"]`))
	banners := createActor("", []byte(`["banner_configuration"]`))
	extraBanners := createActor("", []byte(`["banner_configuration"]`))
	processor := createActor("crisis_operator", nil)
	cfg := command.Config{Timeout: 10 * time.Second, LockTimeout: 3 * time.Second, ReceiptTTL: time.Millisecond, MaxAttempts: 3}
	student := studentauth.AuthorizeRead
	newService := func(config collectionevent.Config) *collectionevent.Service {
		t.Helper()
		service, err := collectionevent.New(db, zap.NewNop(), cfg, config, bytes.Repeat([]byte{81}, 32), student)
		must(err)
		return service
	}
	feature := collectionevent.Config{ExternalDomains: []string{"example.com"}}
	service := newService(feature)
	now := time.Now()
	input := collectionevent.EventInput{
		Title: "开发活动", Intro: "供原生集成验证使用", Mode: "internal",
		OpensAt: now.Add(-time.Hour), ClosesAt: now.Add(time.Hour),
	}
	eventCreateKey := uuid.NewString()
	createdInput := input
	event, err := service.SaveEvent(ctx, activities, eventCreateKey, "", "", createdInput)
	must(err)
	_, err = service.PublicEvent(ctx, event.ID)
	expect(err, command.ErrNotFound)
	_, err = service.AdminEvents(ctx, banners, "configuration", "", 20)
	expect(err, command.ErrForbidden)
	bannerInput := collectionevent.BannerInput{
		Title: "运营图", Target: collectionevent.Target{Kind: "event", EventID: event.ID}, ImageAssetID: "pavilion", Online: true,
	}
	_, err = service.SaveBanner(ctx, banners, uuid.NewString(), "", "", bannerInput)
	expect(err, command.ErrNotFound)
	input.Published, input.ExpectedVersion = true, event.Version
	event, err = service.SaveEvent(ctx, activities, uuid.NewString(), "", event.ID, input)
	must(err)
	candidates, err := service.AdminEvents(ctx, banners, "banner", "", 20)
	must(err)
	if len(candidates.Items) != 1 || candidates.Items[0].ID != event.ID {
		t.Fatal("已公开活动未进入轮播绑定目录", candidates)
	}
	banner, err := service.SaveBanner(ctx, banners, uuid.NewString(), "", "", bannerInput)
	must(err)
	image, err := service.PublicAssetImage(ctx, banner.ImageAssetID)
	must(err)
	if len(image.Data) == 0 {
		t.Fatal("公开素材为空")
	}

	body := collectionevent.SubmissionInput{Title: "测试稿", Body: "纯文字\n正文"}
	sameKey := uuid.NewString()
	var results [2]collectionevent.Submission
	var failures [2]error
	var submitting sync.WaitGroup
	for i := range results {
		submitting.Go(func() {
			results[i], failures[i] = service.Submit(ctx, author, sameKey, "", event.ID, body)
		})
	}
	submitting.Wait()
	for _, err := range failures {
		must(err)
	}
	first, second := results[0], results[1]
	if first.ID == "" || first.ID != second.ID || first.ReceiptNo != second.ReceiptNo ||
		!first.AcceptedAt.Equal(second.AcceptedAt) || first.Status != "pending" {
		t.Fatal("重复提交未取得同一回执", results)
	}
	// 首次提交已落库，核实请求再遇网关错误时，客户端仍须沿用最初的键。
	verified, err := service.Submit(ctx, author, sameKey, "", event.ID, body)
	must(err)
	single, err := service.MyGroups(ctx, author, "", "", 1)
	must(err)
	if verified.ID != first.ID || verified.ReceiptNo != first.ReceiptNo ||
		len(single.Items) != 1 || single.Items[0].EventID != event.ID || single.Items[0].Count != 1 {
		t.Fatal("同一投稿多次核实后未保留唯一稿件和原回执")
	}
	_, err = service.MySubmission(ctx, outsider, "", first.ID)
	expect(err, command.ErrNotFound)
	extra, err := service.Submit(ctx, author, uuid.NewString(), "", event.ID, body)
	must(err)
	if extra.ID == first.ID || extra.ReceiptNo == first.ReceiptNo {
		t.Fatal("独立投稿被合并")
	}
	groups, err := service.MyGroups(ctx, author, "", "", 1)
	must(err)
	if len(groups.Items) != 1 || groups.Items[0].Count != 2 || groups.Items[0].EventID != event.ID {
		t.Fatal("受理稿件分组不完整", groups)
	}
	ticket := groups.Items[0].GroupToken
	_, err = service.MyGroupSubmissions(ctx, outsider, "", event.ID, ticket, "", 1)
	expect(err, command.ErrInvalid)
	_, err = service.MyGroupSubmissions(ctx, author, "", uuid.NewString(), ticket, "", 1)
	expect(err, command.ErrInvalid)
	part, err := service.MyGroupSubmissions(ctx, author, "", event.ID, ticket, "", 1)
	must(err)
	if part.NextCursor == "" || part.Items[0].ID != extra.ID {
		t.Fatal("首稿倒序错误", part)
	}
	rest, err := service.MyGroupSubmissions(ctx, author, "", event.ID, ticket, part.NextCursor, 1)
	must(err)
	if rest.NextCursor != "" || rest.Items[0].ID != first.ID {
		t.Fatal("组内续页错误", rest)
	}
	mine, err := service.MySubmissions(ctx, author, "", "", 1)
	must(err)
	if len(mine.Items) != 1 || mine.NextCursor == "" {
		t.Fatal("本人回执无法分页", mine)
	}
	_, err = service.MySubmissions(ctx, outsider, "", mine.NextCursor, 1)
	expect(err, command.ErrInvalid)
	paused := newService(collectionevent.Config{ExternalDomains: feature.ExternalDomains, PauseSubmissions: true})
	stopped, err := paused.PublicEvent(ctx, event.ID)
	must(err)
	if stopped.Phase != "paused" || stopped.CanSubmit {
		t.Fatal("单独暂停时仍显示开放", stopped)
	}
	_, err = paused.Submit(ctx, author, uuid.NewString(), "", event.ID, body)
	expect(err, command.ErrModeUnavailable)

	// 禁言影响后续新稿，本人的已受理回执仍可核实。
	must(db.Exec(`INSERT INTO public.penalties(id,account_id,level,action_kind,violation_ref,content_version,starts_at,ends_at,reason_ref)
		VALUES (?,?,'general','mute',?,1,now()-interval '1 minute',now()-interval '1 minute'+interval '168 hours',?)`, uuid.NewString(), students[author], uuid.NewString(), uuid.NewString()).Error)
	_, err = service.Submit(ctx, author, uuid.NewString(), "", event.ID, body)
	expect(err, command.ErrForbidden)
	old, err := service.Submit(ctx, author, sameKey, "", event.ID, body)
	must(err)
	if old.ID != first.ID {
		t.Fatal("禁言后原键未返回原稿", old)
	}
	must(db.Exec("DELETE FROM public.penalties WHERE account_id=?", students[author]).Error)

	input.Mode, input.ExternalURL, input.ExpectedVersion = "external", "https://example.com/collect", event.Version
	event, err = service.SaveEvent(ctx, activities, uuid.NewString(), "", event.ID, input)
	must(err)
	noDomain := newService(collectionevent.Config{PauseSubmissions: true})
	latest, err := noDomain.PublicEvent(ctx, event.ID)
	must(err)
	if latest.ExternalURL != "" || latest.Phase != "unavailable" {
		t.Fatal("撤销业务域名后继续下发目标", latest)
	}
	_, err = noDomain.Submit(ctx, author, uuid.NewString(), "", event.ID, body)
	expect(err, command.ErrModeUnavailable)
	_, err = noDomain.Submit(ctx, author, sameKey, "", event.ID, collectionevent.SubmissionInput{Title: "不同稿", Body: body.Body})
	expect(err, command.ErrIdempotencyConflict)
	bannerInput.Online, bannerInput.ExpectedVersion = false, banner.Version
	_, err = service.SaveBanner(ctx, banners, uuid.NewString(), "", banner.ID, bannerInput)
	must(err)
	_, err = service.PublicBanner(ctx, banner.ID)
	expect(err, command.ErrNotFound)
	queue, err := service.AdminSubmissions(ctx, processor, event.ID, "all", "", 20)
	must(err)
	if len(queue.Items) != 2 || !queue.EventHasSubmissions {
		t.Fatal("停收后的运营目录缺失稿件", queue)
	}
	updated, err := service.SetStatus(ctx, processor, uuid.NewString(), "", event.ID, first.ID, collectionevent.StatusInput{
		Status: "accepted", ExpectedVersion: first.Version,
	})
	must(err)
	if len(updated.History) != 1 || updated.History[0].FromStatus != "pending" {
		t.Fatal("处理没有留下准确历史", updated)
	}
	_, err = service.SetStatus(ctx, activities, uuid.NewString(), "", event.ID, first.ID, collectionevent.StatusInput{
		Status: "rejected", ExpectedVersion: first.Version,
	})
	expect(err, command.ErrVersionConflict)
	replayed, err := noDomain.Submit(ctx, author, sameKey, "", event.ID, body)
	must(err)
	if replayed.ID != first.ID || replayed.ReceiptNo != first.ReceiptNo ||
		replayed.Status != "accepted" || !replayed.AcceptedAt.Equal(first.AcceptedAt) {
		t.Fatal("停收后重放未查到原受理及当前状态", replayed)
	}
	profile := collectionevent.BannerInput{
		Title: "公众号", Target: collectionevent.Target{Kind: "profile", OriginalID: "gh_fixture"}, ImageAssetID: "pavilion", Online: true,
	}
	_, err = service.SaveBanner(ctx, banners, uuid.NewString(), "", "", profile)
	expect(err, command.ErrInvalid)
	profile.ProfileEligibilityConfirmed = true
	profileKey := uuid.NewString()
	created, err := service.SaveBanner(ctx, banners, profileKey, "", "", profile)
	must(err)
	t.Run("素材版本、轮播下线移除和首图发布", func(t *testing.T) {
		checkCollectionBannerMedia(t, db, service, activities, banners, extraBanners, event.ID)
	})
	t.Run("同键上传仍在扫描时依赖故障不宣称未写入", func(t *testing.T) {
		secondDB, err := gorm.Open(postgres.New(postgres.Config{DSN: appDSN, PreferSimpleProtocol: true}),
			&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			t.Fatal("第二个实例连接隔离数据库失败")
		}
		pool, err := secondDB.DB()
		must(err)
		t.Cleanup(func() { _ = pool.Close() })
		firstService := newService(feature)
		secondService, err := collectionevent.New(secondDB, zap.NewNop(), cfg, feature, bytes.Repeat([]byte{81}, 32), student)
		must(err)
		checkBannerUploadWhileScanning(t, db, firstService, secondService, banners)
	})
	t.Run("上传取消和对象丢包不留下部分回执，撤权后无法核实", func(t *testing.T) {
		token := createActor("", []byte(`["banner_configuration"]`))
		checkBannerUploadRecovery(t, db, newService(feature), token)
	})
	t.Run("素材直传确认丢包及中转共用原回执", func(t *testing.T) {
		checkBannerDirectUpload(t, db, newService(feature), banners, activities)
	})
	t.Run("多批慢图不会耗尽后续健康图的检查时间", func(t *testing.T) {
		checkBannerListAfterSlowImages(t, newService(feature), banners, event.ID)
	})
	t.Run("已删除轮播不能由过期的普通创建回执重建", func(t *testing.T) {
		offline := profile
		offline.Online, offline.ExpectedVersion = false, created.Version
		row, err := service.SaveBanner(ctx, banners, uuid.NewString(), "", created.ID, offline)
		must(err)
		_, err = service.DeleteBanner(ctx, banners, uuid.NewString(), "", row.ID, collectionevent.DeleteInput{ExpectedVersion: row.Version})
		must(err)
		keyHash := sha256.Sum256([]byte(profileKey))
		must(db.Model(&entity.CommandReceipt{}).Where("command_kind=? AND key_hash=?", "POST /api/v1/admin/home/banners", keyHash[:]).
			Updates(map[string]any{"lifecycle_bound": false, "expires_at": time.Now().Add(-time.Minute)}).Error)
		var before, after int64
		must(db.Model(&entity.CommunityHomeBanner{}).Count(&before).Error)
		_, err = service.SaveBanner(ctx, banners, profileKey, "", "", profile)
		expect(err, command.ErrNotFound)
		must(db.Model(&entity.CommunityHomeBanner{}).Count(&after).Error)
		if before != after {
			t.Fatalf("已删项原键新建了轮播：%d → %d", before, after)
		}
		changed := profile
		changed.Title = "改变原载荷"
		_, err = service.SaveBanner(ctx, banners, profileKey, "", "", changed)
		expect(err, command.ErrIdempotencyConflict)
	})
	t.Run("首图归一化校验并兼容原回执摘要", func(t *testing.T) {
		initial, err := service.HomeHero(ctx, banners, true)
		must(err)
		in := collectionevent.HeroInput{
			Mode: "custom", ImageAssetID: "pavilion", ExpectedVersion: initial.Version,
			Kicker: "\ufeff \u0085欢迎　", Title: "\r\n第一行\r第二行\r\n第三行\ufeff", Subtitle: "　\U0001f41f ",
		}
		custom, err := service.SaveHero(ctx, banners, uuid.NewString(), "", in)
		must(err)
		if custom.Kicker != "欢迎" || custom.Title != "第一行\n第二行\n第三行" || custom.Subtitle != "\U0001f41f" {
			t.Fatal("首图文案规范与显示不一致", custom)
		}
		restoreKey := uuid.NewString()
		restore := collectionevent.HeroInput{Mode: "default", ExpectedVersion: custom.Version}
		cleared, err := service.SaveHero(ctx, banners, restoreKey, "", restore)
		must(err)
		in.ExpectedVersion = cleared.Version
		latest, err := service.SaveHero(ctx, extraBanners, uuid.NewString(), "", in)
		must(err)
		replayed, err := service.SaveHero(ctx, banners, restoreKey, "", restore)
		must(err)
		if replayed != latest || latest.Version != cleared.Version+1 {
			t.Fatal("核实旧首图未返回当前配置", replayed, latest)
		}
		legacy := collectionevent.HeroInput{
			Mode: "custom", ImageAssetID: "pavilion", ExpectedVersion: initial.Version,
			Kicker: "欢迎", Title: "\ufeff", Subtitle: "旧规则接受的文案",
		}
		_, err = service.SaveHero(ctx, banners, uuid.NewString(), "", legacy)
		expect(err, command.ErrInvalid)
		// 二轮允许 BOM 作为非空文案。用二轮原摘要写入已有回执，重放时只读当前配置。
		encoded, err := json.Marshal(struct {
			Kind    string
			Request any
			Checks  []command.Expectation
		}{"collection.hero.configure", legacy, nil})
		must(err)
		requestHash := sha256.Sum256(encoded)
		oldKey := uuid.NewString()
		oldKeyHash, tokenHash := sha256.Sum256([]byte(oldKey)), sha256.Sum256([]byte(banners))
		var row entity.CommunityHomeHero
		must(db.Take(&row).Error)
		var adminID string
		must(db.Model(&entity.Session{}).Where("token_hash=? AND subject_kind='admin'", tokenHash[:]).Select("admin_id").Scan(&adminID).Error)
		must(db.Create(&entity.CommandReceipt{
			ActorKind: "admin", ActorID: adminID, CommandKind: "PUT /api/v1/admin/home/hero",
			KeyHash: oldKeyHash[:], RequestHash: requestHash[:], ResultRef: row.ID,
			LifecycleBound: true, ExpiresAt: time.Now().Add(-time.Minute),
		}).Error)
		replayed, err = service.SaveHero(ctx, banners, oldKey, "", legacy)
		must(err)
		if replayed != latest {
			t.Fatal("历史文案的原键没有回读当前配置", replayed)
		}
	})
	t.Run("原始首图可选用并持久化裁切参数", func(t *testing.T) {
		current, err := service.HomeHero(ctx, banners, true)
		must(err)
		initial, err := service.SaveHero(ctx, banners, uuid.NewString(), "", collectionevent.HeroInput{
			Mode: "default", ExpectedVersion: current.Version,
		})
		must(err)
		center := collectionevent.HeroCrop{X: 50, Y: 50, Scale: 1}
		if initial.ImageAssetID != "home-hero-original" || initial.PreviewURL == "" || initial.Crop != center {
			t.Fatal("默认首图缺少可调素材", initial)
		}
		library, err := service.AssetLibrary(ctx, banners, "原始首图", "", 20)
		must(err)
		if len(library.Items) != 1 || !library.Items[0].Protected || library.Items[0].ImageAssetID != initial.ImageAssetID {
			t.Fatal("原始首图未进入已审素材库", library)
		}
		detail, err := service.AssetDetails(ctx, banners, library.Items[0].ID)
		must(err)
		if detail.ReferenceCount != 1 || len(detail.References) != 1 || detail.References[0].Kind != "hero" ||
			detail.References[0].ImageAssetID != initial.ImageAssetID {
			t.Fatal("原始首图默认使用位置缺失", detail)
		}
		image, err := service.AdminAssetImage(ctx, banners, initial.ImageAssetID)
		must(err)
		if image.MIME != "image/jpeg" || len(image.Data) == 0 {
			t.Fatal("原始首图预览未返回真实 JPEG")
		}
		_, err = service.DeleteAsset(ctx, banners, uuid.NewString(), "", library.Items[0].ID,
			collectionevent.DeleteInput{ExpectedVersion: library.Items[0].Version})
		if err == nil {
			t.Fatal("原始首图不能删除")
		}
		crop := collectionevent.HeroCrop{X: 0, Y: 80.5, Scale: 2.3}
		in := collectionevent.HeroInput{
			Mode: "custom", ImageAssetID: initial.ImageAssetID, ExpectedVersion: initial.Version,
			Kicker: "引导", Title: "标题", Subtitle: "副标题", Crop: &crop,
		}
		withInvalidCrop := in
		withInvalidCrop.Crop = &collectionevent.HeroCrop{X: 101, Y: 100, Scale: 2}
		_, err = service.SaveHero(ctx, banners, uuid.NewString(), "", withInvalidCrop)
		expect(err, command.ErrInvalid)
		key := uuid.NewString()
		saved, err := service.SaveHero(ctx, banners, key, "", in)
		must(err)
		public, err := service.HomeHero(ctx, "", false)
		must(err)
		replay, err := service.SaveHero(ctx, banners, key, "", in)
		must(err)
		if saved.Crop != crop || public.Crop != crop || public.ImageURL == "" || replay != saved {
			t.Fatal("裁切保存、公开投影及原键回执不一致", saved, public, replay)
		}
		reset, err := service.SaveHero(ctx, banners, uuid.NewString(), "", collectionevent.HeroInput{
			Mode: "default", ExpectedVersion: saved.Version,
		})
		must(err)
		if reset.Mode != "default" || reset.Crop != center || reset.ImageAssetID != initial.ImageAssetID {
			t.Fatal("恢复默认仍残留自定义裁切", reset)
		}
	})
	t.Run("裁切请求拒绝歧义且不写配置或回执", func(t *testing.T) {
		testHeroCropHTTP(t, db, service, banners)
	})
	hash := sha256.Sum256([]byte(banners))
	must(db.Exec("UPDATE public.admin_accounts SET community_permissions='[]' WHERE id=(SELECT admin_id FROM public.sessions WHERE token_hash=?)", hash[:]).Error)
	_, err = service.SaveBanner(ctx, banners, profileKey, "", "", profile)
	expect(err, command.ErrForbidden)

	// 同一开放时刻的活动也必须按稳定 ID 分页，运营仍能找到已有稿的旧活动。
	fixtures := make([]entity.CollectionEvent, 21)
	for i := range fixtures {
		fixtures[i] = entity.CollectionEvent{ID: uuid.NewString(), Title: "目录分页样例", Intro: "联调样例",
			Mode: "info", Published: true, OpensAt: now, ClosesAt: now.Add(time.Hour), Version: 1}
	}
	must(db.Create(&fixtures).Error)
	firstPage, err := service.AdminEvents(ctx, processor, "submissions", "", 20)
	must(err)
	if len(firstPage.Items) != 20 || firstPage.NextCursor == "" {
		t.Fatal("活动目录缺少后续游标")
	}
	lastPage, err := service.AdminEvents(ctx, processor, "submissions", firstPage.NextCursor, 20)
	must(err)
	if len(lastPage.Items) != 2 || lastPage.NextCursor != "" || lastPage.Items[1].ID != event.ID {
		t.Fatal("活动目录跨页未找回已有稿的活动", lastPage)
	}
	for _, item := range firstPage.Items {
		if item.ID == lastPage.Items[0].ID {
			t.Fatal("活动目录跨页重复")
		}
	}
	t.Run("删除征集活动隐藏旧入口并保留处理和原回执", func(t *testing.T) {
		link := bannerInput
		link.Online, link.ExpectedVersion = true, 0
		online, err := service.SaveBanner(ctx, extraBanners, uuid.NewString(), "", "", link)
		must(err)
		_, err = service.PublicBanner(ctx, online.ID)
		must(err)
		input := collectionevent.DeleteInput{ExpectedVersion: event.Version}
		_, err = service.DeleteEvent(ctx, extraBanners, uuid.NewString(), "", event.ID, input)
		expect(err, command.ErrForbidden)
		wrong := input
		wrong.ExpectedVersion--
		_, err = service.DeleteEvent(ctx, activities, uuid.NewString(), "", event.ID, wrong)
		expect(err, command.ErrVersionConflict)
		deleteKey := uuid.NewString()
		deleted, err := service.DeleteEvent(ctx, activities, deleteKey, "", event.ID, input)
		must(err)
		replayed, err := service.DeleteEvent(ctx, activities, deleteKey, "", event.ID, input)
		must(err)
		if !deleted.Deleted || deleted.Version != event.Version+1 || deleted != replayed {
			t.Fatal("事件删除回执不一致", deleted, replayed)
		}
		_, err = service.PublicEvent(ctx, event.ID)
		expect(err, command.ErrNotFound)
		_, err = service.PublicBanner(ctx, online.ID)
		expect(err, command.ErrNotFound)
		for view, token := range map[string]string{"configuration": activities, "banner": extraBanners} {
			page, err := service.AdminEvents(ctx, token, view, "", 50)
			must(err)
			for _, row := range page.Items {
				if row.ID == event.ID {
					t.Fatal("已删事件仍在配置目录", view)
				}
			}
		}
		_, err = service.Submit(ctx, author, uuid.NewString(), "", event.ID, body)
		expect(err, command.ErrNotFound)
		old, err := service.Submit(ctx, author, sameKey, "", event.ID, body)
		must(err)
		if old.ID != first.ID || old.ReceiptNo != first.ReceiptNo {
			t.Fatal("删后重试未返回原投稿回执", old)
		}
		items, err := service.AdminSubmissions(ctx, processor, event.ID, "all", "", 20)
		must(err)
		if len(items.Items) != 2 {
			t.Fatal("删后既有稿件不可处理", items)
		}
		_, err = service.SetStatus(ctx, processor, uuid.NewString(), "", event.ID, first.ID, collectionevent.StatusInput{
			Status: "processing", ExpectedVersion: updated.Version,
		})
		must(err)
		original, err := service.MySubmission(ctx, author, "", first.ID)
		must(err)
		if original.Status != "processing" || original.EventTitleAtAccept != first.EventTitleAtAccept {
			t.Fatal("删后投稿进度或原始回执不一致", original)
		}
		createHash := sha256.Sum256([]byte(eventCreateKey))
		must(db.Model(&entity.CommandReceipt{}).Where("command_kind=? AND key_hash=?", "POST /api/v1/admin/events", createHash[:]).
			Updates(map[string]any{"lifecycle_bound": false, "expires_at": time.Now().Add(-time.Minute)}).Error)
		_, err = service.SaveEvent(ctx, activities, eventCreateKey, "", "", createdInput)
		expect(err, command.ErrNotFound)
		var count int64
		must(db.Model(&entity.CollectionConfigurationAction{}).
			Where("target_kind='event' AND target_id=? AND after->>'Deleted'='true'", event.ID).Count(&count).Error)
		if count != 1 {
			t.Fatalf("删除审计数量为 %d", count)
		}
	})
	// 乙的新稿取得受理时间后暂缓提交，首屏必须等待乙并在续页仍看到甲。
	secondInput := createdInput
	secondInput.Published = true
	b, err := service.SaveEvent(ctx, activities, uuid.NewString(), "", "", secondInput)
	must(err)
	a, err := service.SaveEvent(ctx, activities, uuid.NewString(), "", "", secondInput)
	must(err)
	_, err = service.Submit(ctx, outsider, uuid.NewString(), "", b.ID, body)
	must(err)
	_, err = service.Submit(ctx, outsider, uuid.NewString(), "", a.ID, body)
	must(err)
	tx := db.Begin()
	must(tx.Error)
	defer tx.Rollback()
	accountID, err := student(ctx, tx, outsider, cfg.LockTimeout)
	must(err)
	fresh := entity.CollectionSubmission{
		ID: uuid.NewString(), AccountID: accountID, EventID: b.ID,
		ReceiptNo:          "LY-" + strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")),
		EventTitleAtAccept: b.Title, Title: body.Title, Body: body.Body, Status: "pending", Version: 1,
	}
	must(tx.Raw("SELECT clock_timestamp()").Scan(&fresh.AcceptedAt).Error)
	must(tx.Create(&fresh).Error)
	var page collectionevent.Page[collectionevent.SubmissionGroup]
	done := make(chan error, 1)
	go func() {
		var e error
		page, e = service.MyGroups(ctx, outsider, "", "", 1)
		done <- e
	}()
	must(testconfig.WaitForBlockedReader(tx))
	must(tx.Commit().Error)
	must(<-done)
	if len(page.Items) != 1 || page.Items[0].EventID != b.ID || page.Items[0].Count != 2 || page.NextCursor == "" {
		t.Fatal("首屏未包含上界前已受理的最新一稿", page)
	}
	_, err = service.Submit(ctx, outsider, uuid.NewString(), "", a.ID, body)
	must(err)
	tail, err := service.MyGroups(ctx, outsider, "", page.NextCursor, 1)
	must(err)
	if len(tail.Items) != 1 || tail.Items[0].EventID != a.ID || tail.Items[0].Count != 1 || tail.NextCursor != "" {
		t.Fatal("上界后的投稿引起跨组遗漏或重复", tail)
	}
}
