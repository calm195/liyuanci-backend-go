package httpapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
	"github.com/calm195/liyuanci-backend-go/internal/modules/collectionevent"
	"github.com/calm195/liyuanci-backend-go/internal/modules/randomprofile"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
	"github.com/calm195/liyuanci-backend-go/internal/modules/studentauth"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// MediaUploadStore 提供受限的单对象表单和临时对象回读。
type MediaUploadStore interface {
	MediaUploadPolicy(context.Context, string, int64, time.Time, time.Time) (string, map[string]string, error)
	ReadMediaUpload(context.Context, string, int64) ([]byte, error)
}

// MediaUploads 只为已知媒体入口派发直传授权，最终回执仍由原业务处理器生成。
type MediaUploads struct {
	// PreparationDisabled 停止新签发，仍允许确认既有预约。
	PreparationDisabled bool
	CheckBox            func(context.Context, string, string) error
	ReserveStudent      func(context.Context, string, string, string, string, time.Time) error
	Store               MediaUploadStore
	Key                 []byte
	Allow               func(context.Context, string) (bool, error)
}

type mediaUploadInput struct {
	Target    string `json:"target"`
	Method    string `json:"method"`
	Size      int64  `json:"size"`
	Name      string `json:"name"`
	Media     string `json:"media"`
	FormValue string `json:"value,omitempty"`
}

type mediaUploadTicket struct {
	mediaUploadInput
	Expires int64 `json:"expires"`
}

type mediaUploadRoute struct {
	Scope string
	Field string
	Limit int64
}

var boxImageID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var randomAvatarReplaceUpload = regexp.MustCompile(`^/api/v1/admin/random-profiles/avatars/[0-9a-f-]{36}/image$`)

const bannerAssetUploadPath = "/api/v1/admin/home/banner-assets"

func mediaUploadTarget(method, target string) mediaUploadRoute {
	path, query, _ := strings.Cut(target, "?")
	if path == "/api/v1/admin/resource-submission-qr" && method == http.MethodPut {
		values, err := url.ParseQuery(query)
		if err == nil && len(values) == 1 && len(values["expected_version"]) == 1 && validMediaVersion(values.Get("expected_version"), true) {
			return mediaUploadRoute{"resource", "", resourceplaza.SubmissionQRMaxBytes}
		}
	}
	if method != http.MethodPost || query != "" {
		return mediaUploadRoute{}
	}
	switch path {
	case "/api/v1/task-box-feedback-images":
		return mediaUploadRoute{"student", "task_version", wish.ImageMaxBytes}
	case "/api/v1/wish-images":
		return mediaUploadRoute{"student", "", wish.ImageMaxBytes}
	case whisperImageUploadPath:
		return mediaUploadRoute{"student", "", whisper.ImageMaxBytes}
	case "/api/v1/me/avatar":
		return mediaUploadRoute{"avatar", "expected_version", studentauth.AvatarMaxBytes}
	case "/api/v1/admin/resource-files":
		return mediaUploadRoute{"resource", "", resourceplaza.FileMaxBytes}
	case "/api/v1/admin/random-profiles/avatars":
		return mediaUploadRoute{"random_avatar", "name", randomprofile.MaxAvatarBytes}
	case bannerAssetUploadPath:
		return mediaUploadRoute{"banner_asset", "title", collectionevent.AssetMaxBytes}
	default:
		if randomAvatarReplaceUpload.MatchString(path) {
			return mediaUploadRoute{"random_avatar", "expected_version", randomprofile.MaxAvatarBytes}
		}
		if tail, ok := strings.CutPrefix(path, bannerAssetUploadPath+"/"); ok {
			if id, ok := strings.CutSuffix(tail, "/versions"); ok {
				parsed, err := uuid.Parse(id)
				if err == nil && parsed != uuid.Nil && id == parsed.String() {
					return mediaUploadRoute{"banner_asset", "expected_version", collectionevent.AssetMaxBytes}
				}
			}
		}
	}
	return mediaUploadRoute{}
}

func validMediaVersion(value string, allowZero bool) bool {
	version, err := strconv.ParseInt(value, 10, 64)
	return err == nil && strconv.FormatInt(version, 10) == value && (version > 0 || allowZero && version == 0)
}

func (route mediaUploadRoute) valid(input mediaUploadInput) bool {
	if route.Scope == "" || input.Size < 1 || input.Size > route.Limit || !cleanUploadName(input.Name) {
		return false
	}
	if route.Field == "task_version" {
		id, version, ok := strings.Cut(input.FormValue, ":")
		if !ok || !validMediaVersion(version, false) || !boxImageID.MatchString(id) {
			return false
		}
	}
	if route.Field == "expected_version" && !validMediaVersion(input.FormValue, false) ||
		route.Field == "name" && (strings.TrimSpace(input.FormValue) == "" || len(input.FormValue) > 1024) ||
		route.Field == "title" && (len(input.FormValue) > 480 || !collectionevent.ValidAssetUploadTitle(input.FormValue)) ||
		route.Field == "" && input.FormValue != "" {
		return false
	}
	if input.Media != "image/png" && input.Media != "image/jpeg" && input.Media != "application/octet-stream" {
		return false
	}
	if strings.SplitN(input.Target, "?", 2)[0] != "/api/v1/admin/resource-files" {
		return input.Size >= imageinput.MinUploadBytes
	}
	ext := strings.ToLower(filepath.Ext(input.Name))
	return (ext != ".jpg" && ext != ".jpeg" && ext != ".png") || input.Size >= imageinput.MinUploadBytes
}

func cleanUploadName(name string) bool {
	return strings.TrimSpace(name) != "" && len([]rune(name)) <= 200 &&
		!strings.ContainsAny(name, "/\\") && !strings.ContainsFunc(name, unicode.IsControl)
}

// Register 将确认中间件置于原上传路由之前，能力关闭时由客户端继续使用原入口。
func (u MediaUploads) Register(r *gin.Engine, authorize func(context.Context, string, string, string) error) {
	r.Use(func(c *gin.Context) {
		if ticket := c.GetHeader("X-Media-Upload-Ticket"); ticket != "" {
			u.confirm(c, ticket, authorize)
			c.Abort()
		} else {
			c.Next()
		}
	})
	if !u.PreparationDisabled {
		prepare := func(c *gin.Context) { u.prepare(c, authorize) }
		r.POST("/api/v1/media-upload-intents", prepare)
		r.POST("/api/v1/admin/media-upload-intents", prepare)
	}
}

func (u MediaUploads) admit(c *gin.Context, route mediaUploadRoute, authorize func(context.Context, string, string, string) error) (string, string, bool) {
	token, ok := bearer(c)
	if !ok {
		return "", "", false
	}
	key, ok := idempotency(c)
	if !ok {
		return "", "", false
	}
	err := authorize(c.Request.Context(), token, c.GetString("request_id"), route.Scope)
	if err != nil {
		adminError(c, err)
		return "", "", false
	}
	return token, key, true
}

func (u MediaUploads) prepare(c *gin.Context, authorize func(context.Context, string, string, string) error) {
	c.Header("Cache-Control", "no-store")
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	var input mediaUploadInput
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
		adminError(c, command.ErrInvalid)
		return
	}
	route := mediaUploadTarget(input.Method, input.Target)
	if !route.valid(input) || strings.HasPrefix(input.Target, "/api/v1/admin/") != strings.HasPrefix(c.Request.URL.Path, "/api/v1/admin/") {
		adminError(c, command.ErrInvalid)
		return
	}
	token, key, ok := u.admit(c, route, authorize)
	if !ok {
		return
	}
	allowed, err := u.Allow(c.Request.Context(), u.objectMAC(token, "rate", nil))
	if err != nil || !allowed {
		if err == nil {
			err = adminauth.ErrRateLimited
		}
		adminError(c, err)
		return
	}
	now := time.Now()
	raw, _ := json.Marshal(mediaUploadTicket{input, now.Add(30 * time.Minute).Unix()})
	ticket := base64.RawURLEncoding.EncodeToString(raw) + "." + u.objectMAC(token, "ticket\x00"+key, raw)
	if len(ticket) > 4096 {
		adminError(c, command.ErrInvalid)
		return
	}
	staged, expires := u.stagedKey(token, key, input), now.Add(5*time.Minute)
	if route.Scope == "avatar" || route.Scope == "student" {
		purpose := "wish"
		switch input.Target {
		case "/api/v1/me/avatar":
			purpose = "avatar"
		case "/api/v1/task-box-feedback-images":
			purpose = "task_box_feedback"
			if u.CheckBox == nil {
				adminError(c, command.ErrUnavailable)
				return
			}
			if err = u.CheckBox(c.Request.Context(), token, input.FormValue); err != nil {
				adminError(c, err)
				return
			}
		case whisperImageUploadPath:
			purpose = "whisper"
		}
		if u.ReserveStudent == nil {
			adminError(c, command.ErrUnavailable)
			return
		}
		if err = u.ReserveStudent(c.Request.Context(), token, c.GetString("request_id"), purpose, staged, expires); err != nil {
			adminError(c, err)
			return
		}
	}
	location, fields, err := u.Store.MediaUploadPolicy(c.Request.Context(), staged, input.Size, now, expires)
	if err != nil {
		if errors.Is(err, command.ErrUnavailable) {
			mediaUploadFailure(c, http.StatusServiceUnavailable, "MEDIA_UPLOAD_DIRECT_UNAVAILABLE")
		} else {
			adminError(c, err)
		}
		return
	}
	adminResult(c, http.StatusOK, gin.H{"url": location, "fields": fields, "ticket": ticket})
}

func (u MediaUploads) confirm(c *gin.Context, ticket string, authorize func(context.Context, string, string, string) error) {
	c.Header("Cache-Control", "no-store")
	target := c.Request.URL.RequestURI()
	route := mediaUploadTarget(c.Request.Method, target)
	if route.Scope == "" || len(ticket) > 4096 || c.Request.ContentLength > 2 || !emptyUploadConfirmation(c.Request.Body) {
		adminError(c, command.ErrInvalid)
		return
	}
	token, key, ok := u.admit(c, route, authorize)
	if !ok {
		return
	}
	var signed mediaUploadTicket
	encoded, signature, _ := strings.Cut(ticket, ".")
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || !hmac.Equal([]byte(signature), []byte(u.objectMAC(token, "ticket\x00"+key, raw))) ||
		json.Unmarshal(raw, &signed) != nil || signed.Expires <= 0 ||
		signed.Target != target || signed.Method != c.Request.Method || !route.valid(signed.mediaUploadInput) {
		adminError(c, command.ErrInvalid)
		return
	}
	if signed.Expires <= time.Now().Unix() {
		mediaUploadFailure(c, http.StatusServiceUnavailable, "MEDIA_UPLOAD_TICKET_EXPIRED")
		return
	}
	allowed, err := u.Allow(c.Request.Context(), u.objectMAC(token, "confirm-rate", nil))
	if err != nil || !allowed {
		if err == nil {
			err = adminauth.ErrRateLimited
		}
		adminError(c, err)
		return
	}
	data, err := u.Store.ReadMediaUpload(c.Request.Context(), u.stagedKey(token, key, signed.mediaUploadInput), signed.Size)
	defer clear(data)
	if err != nil {
		// 仅临时对象回读失败使用这些错误码。正式入口的错误与回执仍由业务处理器返回。
		switch {
		case errors.Is(err, command.ErrNotFound):
			mediaUploadFailure(c, http.StatusNotFound, "MEDIA_UPLOAD_STAGING_MISSING")
		case errors.Is(err, command.ErrUnavailable):
			mediaUploadFailure(c, http.StatusServiceUnavailable, "MEDIA_UPLOAD_DIRECT_UNAVAILABLE")
		default:
			adminError(c, err)
		}
		return
	}
	if int64(len(data)) != signed.Size {
		adminError(c, command.ErrInvalid)
		return
	}
	if signed.Method == http.MethodPut {
		setUploadBody(c, data, signed.Media)
		c.Next()
		return
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	defer func() { clear(body.Bytes()) }()
	if route.Field == "task_version" {
		id, version, _ := strings.Cut(signed.FormValue, ":")
		err = writer.WriteField("task_id", id)
		if err == nil {
			err = writer.WriteField("expected_version", version)
		}
	} else if route.Field != "" {
		err = writer.WriteField(route.Field, signed.FormValue)
	}
	if err == nil {
		header := textproto.MIMEHeader{
			"Content-Type":        {signed.Media},
			"Content-Disposition": {mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": signed.Name})},
		}
		var part io.Writer
		part, err = writer.CreatePart(header)
		if err == nil {
			_, err = part.Write(data)
		}
	}
	if err != nil || writer.Close() != nil {
		adminError(c, command.ErrUnavailable)
		return
	}
	setUploadBody(c, body.Bytes(), writer.FormDataContentType())
	c.Next()
}

func mediaUploadFailure(c *gin.Context, status int, code string) {
	c.AbortWithStatusJSON(status, gin.H{
		"code":       status,
		"message":    "直传未完成",
		"error_code": code,
		"request_id": c.GetString("request_id"),
	})
}

func emptyUploadConfirmation(body io.Reader) bool {
	if body == nil {
		return true
	}
	data, err := io.ReadAll(io.LimitReader(body, 3))
	return err == nil && (len(data) == 0 || string(data) == "{}")
}

func setUploadBody(c *gin.Context, data []byte, media string) {
	c.Request.Body = io.NopCloser(bytes.NewReader(data))
	c.Request.ContentLength = int64(len(data))
	c.Request.Header.Set("Content-Type", media)
}

func (u MediaUploads) stagedKey(token, key string, input mediaUploadInput) string {
	raw, _ := json.Marshal(input)
	return "media-staging/" + u.objectMAC(token, "object\x00"+key, raw)
}

func (u MediaUploads) objectMAC(token, purpose string, raw []byte) string {
	secret := sha256.Sum256([]byte(token))
	h := hmac.New(sha256.New, u.Key)
	_, _ = h.Write([]byte("direct-media\x00" + purpose + "\x00"))
	_, _ = h.Write(secret[:])
	_, _ = h.Write(raw)
	return hex.EncodeToString(h.Sum(nil))
}
