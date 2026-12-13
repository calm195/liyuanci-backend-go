package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/collectionevent"
)

type bannerTestScanner struct {
	reject bool
	fail   bool
}

func (s *bannerTestScanner) Scan(context.Context, []byte, string) (bool, error) {
	if s.fail {
		return false, context.DeadlineExceeded
	}
	return !s.reject, nil
}

type bannerTestScanFunc func(context.Context, []byte, string) (bool, error)

func (s bannerTestScanFunc) Scan(ctx context.Context, data []byte, media string) (bool, error) {
	return s(ctx, data, media)
}

type slowBannerObjects struct {
	*local.Objects
	wait map[string]bool
}

type unavailableBannerRead struct{ *local.Objects }

func (unavailableBannerRead) Open(context.Context, string, string) (io.ReadCloser, error) {
	return nil, context.DeadlineExceeded
}

type bannerPutResponseLost struct {
	*local.Objects
}

func (o bannerPutResponseLost) PutOnce(ctx context.Context, key string, value []byte) (string, error) {
	if _, err := o.Objects.PutOnce(ctx, key, value); err != nil {
		return "", err
	}
	return "", context.DeadlineExceeded
}

func (o slowBannerObjects) Open(ctx context.Context, key, version string) (io.ReadCloser, error) {
	if o.wait[key] {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return o.Objects.Open(ctx, key, version)
}

func checkBannerListAfterSlowImages(t *testing.T, service *collectionevent.Service, token, eventID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	objects := slowBannerObjects{
		Objects: &local.Objects{Root: t.TempDir(), Logger: zap.NewNop()},
		wait:    make(map[string]bool),
	}
	service.SetBannerMedia(objects, &bannerTestScanner{})
	var healthyID string
	slowIDs := make(map[string]bool)
	for i := range 9 {
		image, err := service.UploadAsset(ctx, token, uuid.NewString(), "", "", "image/jpeg",
			communityTestJPEG(t, uint64(i), 150, 100, 90), collectionevent.AssetRename{Title: "列表读取样例"})
		if err != nil {
			t.Fatal(err)
		}
		banner, err := service.SaveBanner(ctx, token, uuid.NewString(), "", "", collectionevent.BannerInput{
			Title: "列表读取样例", ImageAssetID: image.ImageAssetID, Online: true, Position: 10 + i,
			Target: collectionevent.Target{Kind: "event", EventID: eventID},
		})
		if err != nil {
			t.Fatal(err)
		}
		if i < 8 {
			slowIDs[banner.ID] = true
			objects.wait["banner-asset-images/"+image.ImageAssetID] = true
		} else {
			healthyID = banner.ID
		}
	}
	page, err := service.Banners(ctx, "", false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range page.Items {
		if slowIDs[item.ID] {
			t.Fatal("暂不可校验的轮播不应该新增可点击入口", item.ID)
		}
		found = found || item.ID == healthyID
	}
	if !found {
		t.Fatal("前面两批读取超时后仍应保留健康图")
	}
}

func checkBannerUploadWhileScanning(t *testing.T, db *gorm.DB, first, second *collectionevent.Service, token string) {
	t.Helper()
	for _, tc := range []string{"创建", "替换"} {
		t.Run(tc, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			objects := &local.Objects{Root: t.TempDir(), Logger: zap.NewNop()}
			raw := communityTestJPEG(t, 71, 150, 100, 90)
			input := collectionevent.AssetRename{Title: "扫描时序样例"}
			assetID := ""
			if tc == "替换" {
				first.SetBannerMedia(objects, &bannerTestScanner{})
				original, err := first.UploadAsset(ctx, token, uuid.NewString(), "", "", "image/jpeg",
					communityTestJPEG(t, 54, 150, 100, 90), input)
				if err != nil {
					t.Fatal(err)
				}
				assetID, input = original.ID, collectionevent.AssetRename{ExpectedVersion: original.Version}
			}
			count := func(model any) int64 {
				t.Helper()
				var n int64
				if err := db.Model(model).Count(&n).Error; err != nil {
					t.Fatal(err)
				}
				return n
			}
			assets := count(&entity.CommunityBannerAsset{})
			images := count(&entity.CommunityBannerAssetImage{})
			audits := count(&entity.CollectionConfigurationAction{})
			entered, resume := make(chan struct{}), make(chan struct{})
			first.SetBannerMedia(objects, bannerTestScanFunc(func(scanCtx context.Context, _ []byte, _ string) (bool, error) {
				close(entered)
				select {
				case <-resume:
					return true, nil
				case <-scanCtx.Done():
					return false, scanCtx.Err()
				}
			}))
			second.SetBannerMedia(objects, &bannerTestScanner{fail: true})
			key := uuid.NewString()
			type result struct {
				asset collectionevent.LibraryAsset
				err   error
			}
			done := make(chan result, 1)
			go func() {
				asset, err := first.UploadAsset(ctx, token, key, "", assetID, "image/jpeg", raw, input)
				done <- result{asset, err}
			}()
			var committed result
			var joined bool
			defer func() {
				if !joined {
					cancel()
					<-done
				}
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("原请求没有进入扫描")
			}
			router := httpapi.New(zap.NewNop(), nil)
			httpapi.RegisterCollectionEvents(router, second)
			request := func() *httptest.ResponseRecorder {
				t.Helper()
				path, field, value := "/api/v1/admin/home/banner-assets", "title", input.Title
				if assetID != "" {
					path, field, value = path+"/"+assetID+"/versions", "expected_version", strconv.FormatInt(input.ExpectedVersion, 10)
				}
				var body bytes.Buffer
				form := multipart.NewWriter(&body)
				if err := form.WriteField(field, value); err != nil {
					t.Fatal(err)
				}
				file, err := form.CreateFormFile("file", "round4.jpg")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := file.Write(raw); err != nil {
					t.Fatal(err)
				}
				if err := form.Close(); err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, &body)
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Idempotency-Key", key)
				req.Header.Set("Content-Type", form.FormDataContentType())
				out := httptest.NewRecorder()
				router.ServeHTTP(out, req)
				return out
			}
			if got := request(); got.Code != http.StatusServiceUnavailable || !strings.Contains(got.Body.String(), `"DEPENDENCY_UNAVAILABLE"`) {
				t.Fatalf("竞态期间 HTTP 只能返回依赖不可用：%d %s", got.Code, got.Body.String())
			}
			close(resume)
			committed = <-done
			joined = true
			if committed.err != nil {
				t.Fatal(committed.err)
			}
			got := request()
			var payload struct{ Data collectionevent.LibraryAsset }
			err := json.Unmarshal(got.Body.Bytes(), &payload)
			confirmed := payload.Data
			if got.Code != http.StatusCreated || err != nil || confirmed != committed.asset || confirmed.ImageAssetID == "" {
				t.Fatalf("同键核实未回读原提交，提交 %+v，核实 %+v，HTTP %d，错误 %v", committed.asset, confirmed, got.Code, err)
			}
			wantAssets := assets
			if tc == "创建" {
				wantAssets++
			}
			if count(&entity.CommunityBannerAsset{}) != wantAssets ||
				count(&entity.CommunityBannerAssetImage{}) != images+1 ||
				count(&entity.CollectionConfigurationAction{}) != audits+1 {
				t.Fatal("交错请求重复写入素材、图片或审计")
			}
			hash := sha256.Sum256([]byte(key))
			var receipts []entity.CommandReceipt
			err = db.Where("key_hash=?", hash[:]).Find(&receipts).Error
			if err != nil || len(receipts) != 1 || receipts[0].ResultRef != confirmed.ID ||
				receipts[0].ResultVersionRef == nil || *receipts[0].ResultVersionRef != confirmed.ImageAssetID ||
				receipts[0].ResultVersion == nil || *receipts[0].ResultVersion != confirmed.Version {
				t.Fatalf("原键未唯一且直接记录不可变版本，%+v，错误 %v", receipts, err)
			}
			receipt := db.Model(&entity.CommandReceipt{}).Where("key_hash=?", hash[:])
			if err = receipt.Updates(map[string]any{"result_version_ref": nil, "result_version": nil}).Error; err != nil {
				t.Fatal(err)
			}
			replayed, err := second.UploadAsset(ctx, token, key, "", assetID, "image/jpeg", raw, input)
			if err != nil || replayed != confirmed {
				t.Fatal("可唯一定位的存量回执应返回原图", replayed, err)
			}
			err = db.Where("target_kind='asset' AND target_id=? AND after->>'CurrentImageID'=?", confirmed.ID, confirmed.ImageAssetID).
				Delete(&entity.CollectionConfigurationAction{}).Error
			if err != nil {
				t.Fatal(err)
			}
			_, err = second.UploadAsset(ctx, token, key, "", assetID, "image/jpeg", raw, input)
			if !errors.Is(err, command.ErrBannerUploadRecheckRequired) {
				t.Fatal("无审计的历史回执无法确认，不能重新执行", err)
			}
			if unresolved := request(); unresolved.Code != http.StatusConflict ||
				!strings.Contains(unresolved.Body.String(), `"BANNER_UPLOAD_RECHECK_REQUIRED"`) {
				t.Fatal("HTTP 未区分无法匹配原图片的已受理回执", unresolved.Code, unresolved.Body)
			}
			err = receipt.Updates(map[string]any{"result_version_ref": confirmed.ImageAssetID, "result_version": confirmed.Version}).Error
			if err != nil {
				t.Fatal(err)
			}
			replayed, err = second.UploadAsset(ctx, token, key, "", assetID, "image/jpeg", raw, input)
			if err != nil || replayed != confirmed {
				t.Fatal("新回执应直接确认原图", replayed, err)
			}
		})
	}
}

func checkBannerUploadRecovery(t *testing.T, db *gorm.DB, service *collectionevent.Service, token string) {
	t.Helper()
	ctx := context.Background()
	key := uuid.NewString()
	raw := communityTestJPEG(t, 31, 150, 100, 90)
	input := collectionevent.AssetRename{Title: "请求恢复样例"}
	objects := &local.Objects{Root: t.TempDir(), Logger: zap.NewNop()}
	upload := func(ctx context.Context) (collectionevent.LibraryAsset, error) {
		return service.UploadAsset(ctx, token, key, "", "", "image/jpeg", raw, input)
	}
	assertNoReceipt := func() {
		t.Helper()
		hash := sha256.Sum256([]byte(key))
		var receipts, assets int64
		if err := db.Model(&entity.CommandReceipt{}).Where("key_hash=?", hash[:]).Count(&receipts).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&entity.CommunityBannerAsset{}).Where("title=?", input.Title).Count(&assets).Error; err != nil {
			t.Fatal(err)
		}
		if receipts != 0 || assets != 0 {
			t.Fatal("失败时产生了部分回执或目录", receipts, assets)
		}
	}
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.SetBannerMedia(objects, bannerTestScanFunc(func(scanCtx context.Context, _ []byte, _ string) (bool, error) {
		cancel()
		return false, scanCtx.Err()
	}))
	if _, err := upload(requestCtx); !errors.Is(err, context.Canceled) {
		t.Fatal("取消原请求后继续处理", err)
	}
	assertNoReceipt()
	service.SetBannerMedia(bannerPutResponseLost{objects}, &bannerTestScanner{})
	if _, err := upload(ctx); !errors.Is(err, command.ErrUnavailable) {
		t.Fatal("对象写入后丢响应应保持未决", err)
	}
	assertNoReceipt()
	service.SetBannerMedia(objects, &bannerTestScanner{})
	asset, err := upload(ctx)
	if err != nil || asset.ImageAssetID == "" {
		t.Fatal("存储恢复后原请求未复用对象", asset, err)
	}
	tokenHash := sha256.Sum256([]byte(token))
	if err := db.Exec("UPDATE public.admin_accounts SET community_permissions='[]'::jsonb WHERE id=(SELECT admin_id FROM public.sessions WHERE token_hash=?)", tokenHash[:]).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := upload(ctx); !errors.Is(err, command.ErrForbidden) || got.ID != "" {
		t.Fatal("撤权后仍可读取已有上传结果", got, err)
	}
}

func communityTestJPEG(t *testing.T, seed uint64, width, height, quality int) []byte {
	t.Helper()
	random := rand.NewPCG(seed, seed)
	pixels := image.NewRGBA(image.Rect(0, 0, width, height))
	for i := 0; i < len(pixels.Pix); i += 4 {
		color := random.Uint64()
		pixels.Pix[i], pixels.Pix[i+1], pixels.Pix[i+2], pixels.Pix[i+3] =
			byte(color), byte(color>>8), byte(color>>16), 255
	}
	var output bytes.Buffer
	if err := jpeg.Encode(&output, pixels, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func checkCollectionBannerMedia(t *testing.T, db *gorm.DB, service *collectionevent.Service, activityToken, bannerToken, extraBannerToken, eventID string) {
	t.Helper()
	ctx := context.Background()
	assertError := func(err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Fatalf("结果错误 %v，预期 %v", err, want)
		}
	}
	scanner := &bannerTestScanner{}
	objects := &local.Objects{Root: t.TempDir(), Logger: zap.NewNop()}
	service.SetBannerMedia(objects, scanner)
	firstRaw := communityTestJPEG(t, 11, 1500, 1000, 90)
	secondRaw := communityTestJPEG(t, 23, 250, 100, 90)
	router := httpapi.New(zap.NewNop(), nil)
	httpapi.RegisterCollectionEvents(router, service)
	serve := func(req *http.Request, want int) *httptest.ResponseRecorder {
		t.Helper()
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("%s %s 返回 %d，预期 %d：%s", req.Method, req.URL, out.Code, want, out.Body)
		}
		return out
	}
	// 验证代理前的路由预算确实允许图片超过普通请求上限，同时不得放宽业务上限。
	if len(firstRaw) <= 1<<20 {
		t.Fatal("上传样张须超过 1 MiB")
	}
	var request bytes.Buffer
	form := multipart.NewWriter(&request)
	assertError(form.WriteField("title", "素材生命周期样例"), nil)
	file, err := form.CreateFormFile("file", "banner.jpg")
	assertError(err, nil)
	_, err = file.Write(firstRaw)
	assertError(err, nil)
	assertError(form.Close(), nil)
	key := uuid.NewString()
	originalUpload := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/home/banner-assets", bytes.NewReader(request.Bytes()))
		req.Header.Set("Content-Type", form.FormDataContentType())
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("Authorization", "Bearer "+bannerToken)
		return req
	}
	response := serve(originalUpload(), http.StatusCreated)
	var initial struct {
		Data collectionevent.LibraryAsset `json:"data"`
	}
	assertError(json.Unmarshal(response.Body.Bytes(), &initial), nil)
	asset := initial.Data
	if asset.ID == "" || asset.ImageAssetID == "" || asset.Version != 1 {
		t.Fatal("上传未产生已审版本", asset)
	}
	createInput := collectionevent.AssetRename{Title: asset.Title}
	scanner.fail = true
	replayedAsset, err := service.UploadAsset(ctx, bannerToken, key, "", "", "image/jpeg", firstRaw, createInput)
	assertError(err, nil)
	if replayedAsset.ID != asset.ID {
		t.Fatal("扫描失败时未找回已成功的原请求", replayedAsset)
	}
	_, err = service.UploadAsset(ctx, bannerToken, uuid.NewString(), "", "", "image/jpeg", secondRaw, createInput)
	assertError(err, command.ErrUnavailable)
	_, err = service.UploadAsset(ctx, bannerToken, key, "", "", "image/jpeg", secondRaw, createInput)
	assertError(err, command.ErrIdempotencyConflict)
	scanner.fail = false
	_, err = service.PublicAssetImage(ctx, asset.ImageAssetID)
	assertError(err, command.ErrNotFound)
	_, err = service.AdminAssetImage(ctx, activityToken, asset.ImageAssetID)
	assertError(err, command.ErrForbidden)
	preview := func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, asset.PreviewURL, nil)
		req.Header.Set("Authorization", "Bearer "+bannerToken)
		return req
	}
	service.SetBannerMedia(unavailableBannerRead{objects}, scanner)
	serve(preview(), http.StatusServiceUnavailable)
	service.SetBannerMedia(objects, scanner)
	if out := serve(preview(), http.StatusOK); out.Header().Get("Content-Type") != "image/jpeg" || out.Body.Len() <= 0 {
		t.Fatal("授权预览未返回实际 JPEG 类型")
	}
	page, err := service.AssetLibrary(ctx, bannerToken, " ", "", 1)
	assertError(err, nil)
	if len(page.Items) != 1 || page.Items[0].ID != asset.ID || page.NextCursor == "" {
		t.Fatal("素材目录未使用稳定分页", page)
	}
	_, err = service.AssetLibrary(ctx, bannerToken, asset.Title, page.NextCursor, 1)
	assertError(err, command.ErrInvalid)

	bannerInput := collectionevent.BannerInput{
		Title: "已发布轮播", Target: collectionevent.Target{Kind: "event", EventID: eventID}, Online: true,
		ImageAssetID: asset.ImageAssetID,
	}
	banner, err := service.SaveBanner(ctx, bannerToken, uuid.NewString(), "", "", bannerInput)
	assertError(err, nil)
	offlineInput := bannerInput
	offlineInput.Online = false
	offline, err := service.SaveBanner(ctx, bannerToken, uuid.NewString(), "", "", offlineInput)
	assertError(err, nil)
	_, err = service.DeleteBanner(ctx, bannerToken, uuid.NewString(), "", banner.ID, collectionevent.DeleteInput{ExpectedVersion: banner.Version})
	assertError(err, command.ErrConflict)
	_, err = service.PublicAssetImage(ctx, asset.ImageAssetID)
	assertError(err, nil)
	replaceInput := collectionevent.AssetRename{ExpectedVersion: asset.Version}
	scanner.reject = true
	_, err = service.UploadAsset(ctx, bannerToken, uuid.NewString(), "", asset.ID, "image/jpeg", secondRaw, replaceInput)
	assertError(err, command.ErrContentViolation)
	scanner.reject = false
	replaceKey := uuid.NewString()
	replaced, err := service.UploadAsset(ctx, extraBannerToken, replaceKey, "", asset.ID, "image/jpeg", secondRaw, replaceInput)
	assertError(err, nil)
	if replaced.ImageAssetID == asset.ImageAssetID || replaced.ReferenceCount != 2 {
		t.Fatal("换图意外覆盖已有引用", replaced)
	}
	_, err = service.UploadAsset(ctx, bannerToken, key, "", "", "image/jpeg", firstRaw, createInput)
	assertError(err, command.ErrBannerUploadAssetChanged)
	if changed := serve(originalUpload(), http.StatusConflict); !strings.Contains(changed.Body.String(), `"BANNER_UPLOAD_ASSET_CHANGED"`) {
		t.Fatal("HTTP 未区分素材改版的已受理回执", changed.Body)
	}
	renamed, err := service.RenameAsset(ctx, bannerToken, uuid.NewString(), "", replaced.ID,
		collectionevent.AssetRename{ExpectedVersion: replaced.Version, Title: "已改名"})
	assertError(err, nil)
	_, err = service.UploadAsset(ctx, extraBannerToken, replaceKey, "", asset.ID, "image/jpeg", secondRaw, replaceInput)
	assertError(err, command.ErrBannerUploadAssetChanged)
	detail, err := service.AssetDetails(ctx, bannerToken, renamed.ID)
	assertError(err, nil)
	if len(detail.Versions) != 2 || len(detail.References) != 2 || detail.Title != "已改名" {
		t.Fatal("素材引用及历史版本不完整", detail)
	}
	for _, reference := range detail.References {
		if reference.ImageAssetID != asset.ImageAssetID || reference.Title != banner.Title {
			t.Fatal("改名或换图意外改变了既有轮播", reference)
		}
	}
	hero, err := service.HomeHero(ctx, "", false)
	assertError(err, nil)
	if hero.Mode != "default" || hero.Version != 1 {
		t.Fatal("空配置未保留默认首图", hero)
	}
	heroInput := collectionevent.HeroInput{
		Mode: "custom", ImageAssetID: replaced.ImageAssetID, ExpectedVersion: hero.Version,
		Kicker: "欢迎来到", Title: "新版首图\n第二行", Subtitle: "纯文字",
	}
	published, err := service.SaveHero(ctx, bannerToken, uuid.NewString(), "", heroInput)
	assertError(err, nil)
	_, err = service.SaveHero(ctx, bannerToken, uuid.NewString(), "", heroInput)
	assertError(err, command.ErrVersionConflict)
	hero, err = service.HomeHero(ctx, "", false)
	assertError(err, nil)
	if hero.Mode != "custom" || hero.Title != heroInput.Title || !strings.HasSuffix(hero.ImageURL, replaced.ImageAssetID) ||
		hero.PreviewURL != "" || hero.ImageAssetID != "" {
		t.Fatal("公开首图投影错误", hero)
	}
	_, err = service.PublicAssetImage(ctx, replaced.ImageAssetID)
	assertError(err, nil)
	onlineReplacement := bannerInput
	onlineReplacement.ImageAssetID = replaced.ImageAssetID
	replacementBanner, err := service.SaveBanner(ctx, bannerToken, uuid.NewString(), "", "", onlineReplacement)
	assertError(err, nil)
	assertError(objects.RemovePreparedImageObject(ctx, "banner-asset-images/"+replaced.ImageAssetID), nil)
	_, err = service.PublicBanner(ctx, replacementBanner.ID)
	assertError(err, command.ErrNotFound)
	_, err = service.PublicAssetImage(ctx, replaced.ImageAssetID)
	assertError(err, command.ErrNotFound)
	visible, err := service.Banners(ctx, "", false)
	assertError(err, nil)
	foundGood := false
	for _, row := range visible.Items {
		foundGood = foundGood || row.ID == banner.ID
		if row.ID == replacementBanner.ID {
			t.Fatal("公开列表仍返回坏图入口", row)
		}
	}
	if !foundGood {
		t.Fatal("坏图入口影响了其他有效轮播", visible)
	}
	onlineReplacement.Online, onlineReplacement.ExpectedVersion = false, replacementBanner.Version
	replacementBanner, err = service.SaveBanner(ctx, bannerToken, uuid.NewString(), "", replacementBanner.ID, onlineReplacement)
	assertError(err, nil)
	_, err = service.DeleteBanner(ctx, bannerToken, uuid.NewString(), "", replacementBanner.ID,
		collectionevent.DeleteInput{ExpectedVersion: replacementBanner.Version})
	assertError(err, nil)
	hero, err = service.HomeHero(ctx, "", false)
	assertError(err, nil)
	if hero.Mode != "default" || hero.Version != published.Version || hero.Title != "" {
		t.Fatal("失效图片未整组回退", hero)
	}
	heroInput.ExpectedVersion = published.Version
	_, err = service.SaveHero(ctx, bannerToken, uuid.NewString(), "", heroInput)
	assertError(err, command.ErrBannerImageInvalid)
	current, err := service.HomeHero(ctx, bannerToken, true)
	assertError(err, nil)
	if current != published {
		t.Fatal("失效图片导致已发布版本变化", current, published)
	}
	badBanner := bannerInput
	badBanner.ImageAssetID = replaced.ImageAssetID
	_, err = service.SaveBanner(ctx, bannerToken, uuid.NewString(), "", "", badBanner)
	assertError(err, command.ErrBannerImageInvalid)
	bannerInput.Online, bannerInput.ExpectedVersion = false, banner.Version
	banner, err = service.SaveBanner(ctx, bannerToken, uuid.NewString(), "", banner.ID, bannerInput)
	assertError(err, nil)
	_, err = service.PublicAssetImage(ctx, asset.ImageAssetID)
	assertError(err, command.ErrNotFound)
	restored, err := service.SaveHero(ctx, bannerToken, uuid.NewString(), "", collectionevent.HeroInput{
		Mode: "default", ExpectedVersion: published.Version,
	})
	assertError(err, nil)
	if restored.Mode != "default" || restored.ImageAssetID == replaced.ImageAssetID || restored.Title != "" {
		t.Fatal("恢复默认没有解除旧图与文案", restored)
	}
	_, err = service.PublicAssetImage(ctx, replaced.ImageAssetID)
	assertError(err, command.ErrNotFound)
	removeAsset := collectionevent.DeleteInput{ExpectedVersion: renamed.Version}
	_, err = service.DeleteAsset(ctx, bannerToken, uuid.NewString(), "", asset.ID, removeAsset)
	assertError(err, command.ErrConflict)
	audits := func(bannerID string) int64 {
		t.Helper()
		var count int64
		assertError(db.Model(&entity.CollectionConfigurationAction{}).Where("target_kind='banner' AND target_id=?", bannerID).Count(&count).Error, nil)
		return count
	}
	for _, row := range []collectionevent.Banner{banner, offline} {
		before := audits(row.ID)
		deleteKey := uuid.NewString()
		in := collectionevent.DeleteInput{ExpectedVersion: row.Version}
		deleted, err := service.DeleteBanner(ctx, bannerToken, deleteKey, "", row.ID, in)
		assertError(err, nil)
		again, err := service.DeleteBanner(ctx, bannerToken, deleteKey, "", row.ID, in)
		assertError(err, nil)
		if !again.Deleted || again != deleted || again.ID != row.ID || again.Version != row.Version+1 || audits(row.ID) != before+1 {
			t.Fatal("移除轮播重放未保留回执", again)
		}
		_, err = service.PublicBanner(ctx, row.ID)
		assertError(err, command.ErrNotFound)
	}
	// 素材删除和新绑定在不同后台会话下并发，两条命令至多一条生效。
	var deleteErr, bindErr error
	var bound collectionevent.Banner
	var concurrent sync.WaitGroup
	concurrent.Go(func() {
		_, deleteErr = service.DeleteAsset(ctx, bannerToken, uuid.NewString(), "", asset.ID, removeAsset)
	})
	concurrent.Go(func() {
		bound, bindErr = service.SaveBanner(ctx, extraBannerToken, uuid.NewString(), "", "", offlineInput)
	})
	concurrent.Wait()
	switch {
	case deleteErr == nil:
		assertError(bindErr, command.ErrBannerImageInvalid)
	case bindErr == nil:
		assertError(deleteErr, command.ErrConflict)
		_, err = service.DeleteBanner(ctx, extraBannerToken, uuid.NewString(), "", bound.ID, collectionevent.DeleteInput{ExpectedVersion: bound.Version})
		assertError(err, nil)
		_, err = service.DeleteAsset(ctx, bannerToken, uuid.NewString(), "", asset.ID, removeAsset)
		assertError(err, nil)
	default:
		t.Fatalf("并发删除 %v，绑定 %v", deleteErr, bindErr)
	}
	if removed := serve(originalUpload(), http.StatusNotFound); !strings.Contains(removed.Body.String(), `"BANNER_UPLOAD_ASSET_REMOVED"`) {
		t.Fatal("HTTP 未区分素材已删除的已受理回执", removed.Body)
	}
	_, err = service.PublicEvent(ctx, eventID)
	assertError(err, nil)
}
