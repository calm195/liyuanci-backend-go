package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/calm195/liyuanci-backend-go/internal/config"
	"github.com/calm195/liyuanci-backend-go/internal/modules/blockpolicy"
	"github.com/calm195/liyuanci-backend-go/internal/modules/studentauth"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// TestPostgresPreviewShutdown 演练完整体验进程启停，微信和对象存储仅连接隔离夹具。
func TestPostgresPreviewShutdown(t *testing.T) {
	if testconfig.Value("preview_nginx_binary") == "" {
		t.Skip("需显式提供隔离 Nginx 二进制")
	}
	testPostgresBusinessRuntime(t, true)
}

func fixtureMediaConfig() config.WeChatMedia {
	return config.WeChatMedia{
		Origin: "https://formal.example.invalid", Token: "SyntheticPreviewToken",
		EncodingAESKey: base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{22}, 32)),
	}
}

type previewShutdownFixture struct {
	formalProcesses                                                                 []*runtimeProcess
	config                                                                          config.Config
	dsn, formal, nginx, directory, executable, serverBin, workerBin, initBin, admin string
	wechat                                                                          *businessWeChatFixture
	start                                                                           func([]string, string, ...string) *runtimeProcess
	wait                                                                            func(string, func() bool, ...*runtimeProcess)
	oneShot                                                                         func(string, bool, ...string)
	request                                                                         func(string, string, string, any, int, any)
	login                                                                           func(string) studentauth.Session
	verify                                                                          func(string)
}

func testPreviewShutdown(t *testing.T, f previewShutdownFixture) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	port := func() string {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		must(err)
		defer listener.Close()
		return listener.Addr().String()
	}
	healthy := func(address, path string) bool {
		client := &http.Client{Timeout: 500 * time.Millisecond}
		resp, err := client.Get("http://" + address + path)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == 200
	}
	redisBin, err := exec.LookPath("redis-server")
	must(err)
	previewDir := filepath.Join(f.directory, "preview")
	must(os.Mkdir(previewDir, 0700))
	previewDB, dsn, _ := applicationDatabase(t, f.dsn)
	preview := f.config
	preview.MasterKey = bytes.Repeat([]byte{83}, 32)
	preview.Database = databaseSettings(dsn)
	preview.Database.MaxOpen, preview.Database.MaxIdle = 2, 1
	preview.Server.Address = port()
	preview.Redis.Address = port()
	preview.Redis.Password = uuid.NewString()
	preview.Business.Runtime.JournalFile = filepath.Join(previewDir, "deletions.json")
	preview.Business.WeChatMedia.Origin = "https://preview.example.invalid"
	preview.Business.WeChatMedia.SourcePrefix = "/preview"
	preview.Business.WeChatMedia.RelayAddress = port()
	preview.Business.WeChatMedia.RelaySpool = filepath.Join(previewDir, "spool")
	configFile := filepath.Join(previewDir, "production.yaml")
	must(os.WriteFile(filepath.Join(previewDir, "common.yaml"), mustYAML(t, preview), 0600))
	must(os.WriteFile(configFile, []byte("environment: production\n"), 0600))
	_, redisPort, err := net.SplitHostPort(preview.Redis.Address)
	must(err)
	redisConf := filepath.Join(previewDir, "redis.conf")
	must(os.WriteFile(redisConf, []byte("bind 127.0.0.1\nport "+redisPort+"\nrequirepass "+preview.Redis.Password+"\nsave \"\"\n"), 0600))
	redisProc := f.start(nil, redisBin, redisConf)
	f.wait("体验 Redis", func() bool {
		conn, err := net.DialTimeout("tcp", preview.Redis.Address, 200*time.Millisecond)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	}, redisProc)
	f.oneShot(f.initBin, true, "-config", configFile)
	must(blockpolicy.Enable(context.Background(), previewDB, zap.NewNop()))
	f.oneShot(f.serverBin, true, "-config", configFile, "-check")
	startPreviewAPI := func() *runtimeProcess {
		api := f.start([]string{businessFixtureAddress + "=" + f.wechat.URL, businessFixtureConfig + "=" + configFile}, f.executable, "-test.run=^TestBusinessWeChatFixtureServer$")
		f.wait("体验 API", func() bool { return healthy(preview.Server.Address, "/readyz") }, api)
		return api
	}
	api := startPreviewAPI()
	relay := f.start(nil, f.serverBin, "-config", configFile, "-media-relay")
	workers := []*runtimeProcess{}
	for _, kind := range []string{"card", "content", "whispers", "account", "evidence"} {
		f.oneShot(f.workerBin, true, "-config", configFile, "-kind", kind, "-check")
		workers = append(workers, f.start(nil, f.workerBin, "-config", configFile, "-kind", kind))
	}

	nginxAddress := port()
	relayInclude, err := os.ReadFile("../../deploy/preview/nginx-relay.inc")
	must(err)
	mirrorInclude, err := filepath.Abs("../../deploy/preview/nginx-mirror.inc")
	must(err)
	nginxDir := filepath.Join(previewDir, "nginx")
	must(os.MkdirAll(filepath.Join(nginxDir, "logs"), 0700))
	nginxConfig := fmt.Sprintf(`
daemon off;
master_process off;
pid %s/nginx.pid;
error_log stderr error;
events { worker_connections 64; }
http {
    access_log off;
    client_body_temp_path %s/client;
    proxy_temp_path %s/proxy;
    fastcgi_temp_path %s/fastcgi;
    uwsgi_temp_path %s/uwsgi;
    scgi_temp_path %s/scgi;
    server {
        listen %s;
        location / { proxy_pass http://%s; }
        location = %s {
            include %s;
            proxy_pass http://%s;
        }
        %s
    }
}`, nginxDir, nginxDir, nginxDir, nginxDir, nginxDir, nginxDir, nginxAddress, f.formal, mediaCallbackPath, mirrorInclude, f.formal,
		strings.ReplaceAll(string(relayInclude), "127.0.0.1:18082", preview.Business.WeChatMedia.RelayAddress))
	nginxPath := filepath.Join(nginxDir, "nginx.conf")
	must(os.WriteFile(nginxPath, []byte(nginxConfig), 0600))
	nginx := f.start(nil, f.nginx, "-p", nginxDir, "-c", nginxPath)
	f.wait("Nginx 正式入口", func() bool { return healthy(nginxAddress, "/readyz") }, nginx)

	client := &http.Client{Timeout: 5 * time.Second}
	do := func(method, address, path, contentType, token, key string, body []byte, status int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+address+path, bytes.NewReader(body))
		must(err)
		req.Header.Set("Content-Type", contentType)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		resp, err := client.Do(req)
		must(err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		must(err)
		if resp.StatusCode != status {
			t.Fatalf("%s %s: %d，需要 %d，响应 %s", method, path, resp.StatusCode, status, data)
		}
		return data
	}
	login := func(address string) studentauth.Session {
		t.Helper()
		body, err := json.Marshal(map[string]string{"code": businessFixtureAuthor, "client_request_id": uuid.NewString()})
		must(err)
		var envelope struct{ Data studentauth.Session }
		req, err := http.NewRequest("POST", "http://"+address+"/api/v1/auth/wechat-sessions", bytes.NewReader(body))
		must(err)
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		must(err)
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("登录失败：%d", res.StatusCode)
		}
		must(json.NewDecoder(res.Body).Decode(&envelope))
		if envelope.Data.Token == "" {
			t.Fatal("登录未发放会话")
		}
		return envelope.Data
	}
	upload := func(address string, session studentauth.Session) (fixtureMedia, func()) {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		must(form.WriteField("expected_version", strconv.FormatInt(session.Me.Version, 10)))
		part, err := form.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {`form-data; name="file"; filename="isolated.png"`},
			"Content-Type":        {"image/png"},
		})
		must(err)
		pixels := image.NewRGBA(image.Rect(0, 0, 32, 32))
		pixels.Set(0, 0, color.RGBA{R: 255, A: 255})
		var encoded bytes.Buffer
		must(png.Encode(&encoded, pixels))
		_, err = part.Write(testconfig.ImageUploadFixture(encoded.Bytes()))
		must(err)
		must(form.Close())
		key := uuid.NewString()
		data := do("POST", address, "/api/v1/me/avatar", form.FormDataContentType(), session.Token, key, body.Bytes(), 409)
		if !bytes.Contains(data, []byte("MEDIA_REVIEW_PENDING")) {
			t.Fatalf("预期媒体待审：%s", data)
		}
		var media fixtureMedia
		select {
		case media = <-f.wechat.media:
		case <-time.After(3 * time.Second):
			t.Fatal("微信夹具未收到送审")
		}
		source, err := url.Parse(media.Source)
		must(err)
		if address == preview.Server.Address {
			if source.Path != "/preview"+mediaSourcePath {
				t.Fatal("体验取图地址未使用独立路径")
			}
			source.Path = strings.TrimPrefix(source.Path, "/preview")
		}
		if image := do("GET", address, source.RequestURI(), "", "", "", nil, 200); !bytes.HasPrefix(image, []byte("\x89PNG")) {
			t.Fatal("微信取图未返回 PNG")
		}
		return media, func() {
			data := do("POST", address, "/api/v1/me/avatar", form.FormDataContentType(), session.Token, key, body.Bytes(), 200)
			var result struct{ Data studentauth.Me }
			must(json.Unmarshal(data, &result))
			if result.Data.AvatarID == nil || result.Data.Version <= session.Me.Version {
				t.Fatal("审核后原请求未完成头像写入")
			}
		}
	}
	callback := func(media fixtureMedia, decision string) {
		t.Helper()
		key, err := base64.RawStdEncoding.DecodeString(preview.Business.WeChatMedia.EncodingAESKey)
		must(err)
		query, raw := encryptedMediaEvent(t, key, preview.Business.WeChatMedia.Token, preview.Business.WeChatAppID, preview.Business.WeChatAppID, media.Trace, decision)
		reply := do("POST", nginxAddress, mediaCallbackPath+"?"+query.Encode(), "application/json", "", "", raw, 200)
		if string(reply) != "success" {
			t.Fatal("正式入口未按原协议应答")
		}
	}
	previewSession := login(preview.Server.Address)
	media, finishPreview := upload(preview.Server.Address, previewSession)
	api.stop(t)
	callback(media, "pass")
	f.wait("体验 API 停机时镜像回调持久入队", func() bool {
		pending, err := filepath.Glob(filepath.Join(preview.Business.WeChatMedia.RelaySpool, "*.json"))
		return err == nil && len(pending) == 1
	}, relay)
	api = startPreviewAPI()
	f.wait("体验转发投递", func() bool { return strings.Contains(relay.log.String(), "体验审核回调转发完成") }, relay)
	finishPreview()

	relay.stop(t)
	api.stop(t)
	for _, worker := range workers {
		worker.stop(t)
	}
	redisProc.stop(t)
	for _, process := range append(workers, relay, api, redisProc) {
		if err := process.cmd.Process.Signal(syscall.Signal(0)); err == nil {
			t.Fatal("体验进程停止后仍存活")
		}
	}
	formal := login(nginxAddress)
	if formal.Me.ID == previewSession.Me.ID {
		t.Fatal("同一微信在两库未建立独立身份")
	}
	f.verify(formal.Me.ID)
	document := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "%PDF-1.4\npreview-shutdown-fixture")
	}))
	defer document.Close()
	var category, resource struct{ ID string }
	f.request("POST", "/admin/resource-categories", f.admin, map[string]any{"name": "隔离正式资料", "sort_order": 1}, 201, &category)
	f.request("POST", "/admin/resources", f.admin, map[string]any{"title": "正式版资料", "category_id": category.ID, "download_url": document.URL + "/sample.pdf"}, 201, &resource)
	f.request("POST", "/admin/resources/"+resource.ID+"/publish", f.admin, map[string]any{"expected_version": 1}, 200, nil)
	response := do("GET", nginxAddress, "/api/v1/resources/"+resource.ID+"/download-info?expected_version=2", "", formal.Token, "", nil, 200)
	var download struct {
		Data struct {
			URL string `json:"download_url"`
		}
	}
	must(json.Unmarshal(response, &download))
	if download.Data.URL != document.URL+"/sample.pdf" {
		t.Fatal("正式资料下载地址错误")
	}
	res, err := document.Client().Get(download.Data.URL)
	must(err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	must(err)
	if res.StatusCode != 200 || !bytes.HasPrefix(data, []byte("%PDF-1.4")) {
		t.Fatal("正式资料下载失败")
	}

	formalMedia, finishFormal := upload(nginxAddress, formal)
	callback(formalMedia, "pass")
	callback(formalMedia, "risky")
	finishFormal()
	for _, process := range f.formalProcesses {
		if err := process.cmd.Process.Signal(syscall.Signal(0)); err != nil {
			t.Fatal("正式 API 或 worker 未持续运行")
		}
	}
	t.Log("体验 API 短停时已入队的回调在其恢复后补投成功")
	t.Log("体验 API、五类 worker、Redis 和转发停止后，正式登录、资料下载和图片审核终态通过")
}
