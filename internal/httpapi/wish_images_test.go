package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"math/rand"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

type wishImageBudgetSpy struct {
	size        int
	variant     string
	data        []byte
	metadataErr error
	uploadErr   error
}

// TestWhisperImageMultipartBudget 通过全局中间件及上传解析器核对悄悄话配图字节限制。
func TestWhisperImageMultipartBudget(t *testing.T) {
	router := New(zap.NewNop(), func(context.Context) error { return nil })
	router.POST(whisperImageUploadPath, func(c *gin.Context) {
		data, _, err := readImageUpload(c, whisper.ImageMaxBytes)
		defer clear(data)
		if err != nil {
			adminError(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	})
	for _, tc := range []struct {
		size   int
		status int
		code   string
	}{
		{2048, http.StatusBadRequest, "CONTENT_IMAGE_TOO_SMALL"},
		{2049, http.StatusNoContent, ""},
		{2_000_000, http.StatusNoContent, ""},
		{2 << 20, http.StatusNoContent, ""},
		{whisper.ImageMaxBytes, http.StatusNoContent, ""},
		{whisper.ImageMaxBytes + 1, http.StatusBadRequest, "CONTENT_IMAGE_TOO_LARGE"},
	} {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		part, err := writer.CreateFormFile("file", "synthetic.jpg")
		if err != nil {
			t.Fatal(err)
		}
		// 仅验证传输预算，上传解析器根据 JPEG 签名识别格式。
		data := make([]byte, tc.size)
		copy(data, []byte{0xff, 0xd8, 0xff})
		if _, err := part.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, whisperImageUploadPath, &body)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != tc.status || !strings.Contains(res.Body.String(), tc.code) {
			t.Fatalf("%d 字节响应 = %d %s，应返回 %d %s", tc.size, res.Code, res.Body, tc.status, tc.code)
		}
	}
}

func (s *wishImageBudgetSpy) UploadImage(_ context.Context, _, _, _, _ string, r io.Reader) (wish.Image, error) {
	data, e := io.ReadAll(r)
	s.size = len(data)
	if s.uploadErr != nil {
		return wish.Image{}, s.uploadErr
	}
	return wish.Image{ID: uuid.NewString(), ScanState: "approved"}, e
}
func (s *wishImageBudgetSpy) ReadImageVariant(_ context.Context, _, _, _, _, variant string) ([]byte, error) {
	s.variant = variant
	if s.data != nil {
		return bytes.Clone(s.data), nil
	}
	return nil, command.ErrNotFound
}

func (s *wishImageBudgetSpy) PreviewImageRevision(_ context.Context, token, _, id, wishID string) (string, error) {
	if token != "synthetic" || id != "image" || wishID != "wish" || s.metadataErr != nil {
		return "", command.ErrForbidden
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(s.data)), nil
}

func (s *wishImageBudgetSpy) ImageReviewStatus(_ context.Context, token, _, id string) (string, error) {
	if token != "synthetic" || id != "image" {
		return "", command.ErrNotFound
	}
	return "pending", nil
}

func TestWishImageReviewStatus(t *testing.T) {
	spy := &wishImageBudgetSpy{}
	router := New(zap.NewNop(), func(context.Context) error { return nil })
	if err := RegisterWishImages(router, spy); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		token, query string
		status       int
	}{
		{"", "", http.StatusUnauthorized},
		{"other", "", http.StatusNotFound},
		{"synthetic", "?wish_id=other", http.StatusBadRequest},
		{"synthetic", "", http.StatusOK},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/wish-images/image/status"+tc.query, nil)
		if tc.token != "" {
			r.Header.Set("Authorization", "Bearer "+tc.token)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, r)
		if res.Code != tc.status || res.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("状态查询返回 %d，预期 %d：%s", res.Code, tc.status, res.Body)
		}
		if tc.status == http.StatusOK && (!strings.Contains(res.Body.String(), `"scan_state":"pending"`) || spy.variant != "") {
			t.Fatal("状态查询应只返回待审状态，不能读取图片字节")
		}
	}
}

func TestWishImagePreviewRevision(t *testing.T) {
	spy := &wishImageBudgetSpy{data: []byte("preview payload")}
	router := New(zap.NewNop(), func(context.Context) error { return nil })
	if err := RegisterWishImages(router, spy); err != nil {
		t.Fatal(err)
	}
	const path = "/api/v1/wish-images/image?wish_id=wish"
	request := func(query string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path+query, nil)
		r.Header.Set("Authorization", "Bearer synthetic")
		out := httptest.NewRecorder()
		router.ServeHTTP(out, r)
		return out
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(spy.data))
	response := request("&variant=preview&metadata=1")
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"revision":"`+digest+`"`) ||
		response.Header().Get("Cache-Control") != "private, no-store" || spy.variant != "" {
		t.Fatal("元数据授权错误，或触发了图片字节读取", response.Code, response.Body.String())
	}
	spy.metadataErr = command.ErrForbidden
	if response := request("&variant=preview&metadata=1"); response.Code != 403 || strings.Contains(response.Body.String(), digest) {
		t.Fatal("撤权后仍取得版本摘要")
	}
	if response := request("&variant=thumbnail&preview_revision=" + digest); response.Code != 400 {
		t.Fatal("非大图请求接受了大图摘要")
	}
	if response := request("&variant=preview&preview_revision=" + digest); response.Code != 200 || !bytes.Equal(response.Body.Bytes(), spy.data) {
		t.Fatal("成功授权后未返回匹配摘要的图片")
	}
	spy.data = []byte("new preview")
	if response := request("&variant=preview&preview_revision=" + digest); response.Code != 409 || bytes.Contains(response.Body.Bytes(), spy.data) {
		t.Fatal("拿旧摘要读取了新图片")
	}
}

// TestWishImageVariantResponse 验证新增规格透传、真实图片媒体类型及继续禁用客户端共享缓存。
func TestWishImageVariantResponse(t *testing.T) {
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 32, 32)), nil); err != nil {
		t.Fatal(err)
	}
	s := &wishImageBudgetSpy{data: encoded.Bytes()}
	router := New(zap.NewNop(), func(context.Context) error { return nil })
	if err := RegisterWishImages(router, s); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest("GET", "/api/v1/wish-images/test?variant=thumbnail", nil))
	if response.Code != 200 || s.variant != "thumbnail" || response.Header().Get("Content-Type") != "image/jpeg" || response.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("展示图响应不符", response.Code, s.variant, response.Header())
	}
}

// TestWishImageMultipartBudget 验证外层预算允许大于1MiB的合法PNG传到图片领域，超限仍拒绝。
func TestWishImageMultipartBudget(t *testing.T) {
	picture := image.NewNRGBA(image.Rect(0, 0, 800, 800))
	random := rand.New(rand.NewSource(19))
	if _, e := random.Read(picture.Pix); e != nil {
		t.Fatal(e)
	}
	var encoded bytes.Buffer
	if e := png.Encode(&encoded, picture); e != nil {
		t.Fatal(e)
	}
	if encoded.Len() <= 1<<20 || encoded.Len() > wish.ImageMaxBytes {
		t.Fatal("测试图片预算不正确", encoded.Len())
	}
	for _, check := range []struct {
		size       int
		serviceErr error
		code       string
	}{
		{2047, nil, "CONTENT_IMAGE_TOO_SMALL"},
		{2048, nil, "CONTENT_IMAGE_TOO_SMALL"},
		{2049, nil, ""},
		{encoded.Len(), nil, ""},
		{encoded.Len(), imageinput.ErrImageNormalizedTooLarge, "CONTENT_IMAGE_NORMALIZED_TOO_LARGE"},
		{wish.ImageMaxBytes + 1, nil, "CONTENT_IMAGE_TOO_LARGE"},
	} {
		size := check.size
		s := &wishImageBudgetSpy{uploadErr: check.serviceErr}
		router := New(zap.NewNop(), func(context.Context) error { return nil })
		if e := RegisterWishImages(router, s); e != nil {
			t.Fatal(e)
		}
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		h := textproto.MIMEHeader{"Content-Disposition": {`form-data; name="file"; filename="sample.png"`}, "Content-Type": {"image/png"}}
		part, e := writer.CreatePart(h)
		if e != nil {
			t.Fatal(e)
		}
		if size == encoded.Len() {
			_, e = part.Write(encoded.Bytes())
		} else {
			_, e = part.Write(make([]byte, size))
		}
		if e != nil {
			t.Fatal(e)
		}
		if e = writer.Close(); e != nil {
			t.Fatal(e)
		}
		request := httptest.NewRequest("POST", "/api/v1/wish-images", &body)
		request.Header.Set("Content-Type", writer.FormDataContentType())
		request.Header.Set("Authorization", "Bearer synthetic")
		request.Header.Set("Idempotency-Key", uuid.NewString())
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if check.code == "" {
			if response.Code != 200 || s.size != size {
				t.Fatalf("合法大图被截断：status=%d size=%d", response.Code, s.size)
			}
		} else if response.Code != 400 || !strings.Contains(response.Body.String(), check.code) ||
			(check.serviceErr == nil && s.size != 0) {
			t.Fatalf("没有返回明确的上传限制：status=%d size=%d body=%s", response.Code, s.size, response.Body.String())
		}
	}
}
