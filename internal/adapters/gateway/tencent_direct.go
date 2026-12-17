package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	cos "github.com/tencentyun/cos-go-sdk-v5"
)

const stagingPrefix = "media-staging/"

var stagingKey = regexp.MustCompile(`^media-staging/[0-9a-f]{64}$`)

// MediaUploadPolicy 返回单个临时对象的私有 COS POST 表单。
func (t *Tencent) MediaUploadPolicy(ctx context.Context, key string, size int64, now, expires time.Time) (_ string, _ map[string]string, err error) {
	defer t.complete("cos_direct_upload_policy", time.Now(), &err)
	if !stagingKey.MatchString(key) || size <= 0 || size > t.maxObjectBytes || !expires.After(now) || expires.Sub(now) > 5*time.Minute {
		return "", nil, command.ErrInvalid
	}
	if err = t.requireUnversioned(ctx); err != nil {
		return "", nil, err
	}
	if err = t.checkStagingExpiration(ctx, now); err != nil {
		return "", nil, err
	}
	transport := t.client.Transport.(*cos.AuthorizationTransport)
	// COS POST Object 使用政策 JSON 的 SHA-1 摘要签名，不使用普通 REST 的签名格式。
	keyTime := strconv.FormatInt(now.Unix(), 10) + ";" + strconv.FormatInt(expires.Unix(), 10)
	fields := map[string]string{
		"key": t.scopedObjectKey(key), "acl": "private", "success_action_status": "204",
		"x-cos-forbid-overwrite": "true", "q-sign-algorithm": "sha1", "q-ak": transport.SecretID,
	}
	if transport.SessionToken != "" {
		fields["x-cos-security-token"] = transport.SessionToken
	}
	conditions := []any{map[string]string{"bucket": t.bucket}, map[string]string{"q-sign-time": keyTime}, []any{"content-length-range", size, size}}
	for _, key := range []string{"key", "acl", "success_action_status", "x-cos-forbid-overwrite", "q-sign-algorithm", "q-ak"} {
		conditions = append(conditions, map[string]string{key: fields[key]})
	}
	policy, err := json.Marshal(struct {
		Expiration string `json:"expiration"`
		Conditions []any  `json:"conditions"`
	}{expires.UTC().Format(time.RFC3339), conditions})
	if err != nil {
		return "", nil, command.ErrUnavailable
	}
	mac := func(key []byte, value string) string {
		h := hmac.New(sha1.New, key)
		_, _ = h.Write([]byte(value))
		return hex.EncodeToString(h.Sum(nil))
	}
	digest := sha1.Sum(policy)
	fields["policy"] = base64.StdEncoding.EncodeToString(policy)
	fields["q-key-time"] = keyTime
	fields["q-signature"] = mac([]byte(mac([]byte(transport.SecretKey), keyTime)), hex.EncodeToString(digest[:]))
	return t.publicObjects, fields, nil
}

func (t *Tencent) checkStagingExpiration(ctx context.Context, now time.Time) error {
	t.lifecycleMu.Lock()
	defer t.lifecycleMu.Unlock()
	if now.Before(t.stagingVerifiedUntil) {
		return nil
	}
	status, _, raw, err := t.request(ctx, http.MethodGet, t.objects+"/?lifecycle", nil, nil, 64<<10)
	defer clear(raw)
	var config struct {
		XMLName xml.Name `xml:"LifecycleConfiguration"`
		Rules   []struct {
			Status       string `xml:"Status"`
			LegacyPrefix string `xml:"Prefix"`
			Filter       struct {
				Prefix string `xml:"Prefix"`
				Raw    string `xml:",innerxml"`
			} `xml:"Filter"`
			Days int `xml:"Expiration>Days"`
		} `xml:"Rule"`
	}
	if err != nil || status != http.StatusOK || decodeTencentXML(raw, &config) != nil {
		return command.ErrUnavailable
	}
	prefix := t.scopedObjectKey(stagingPrefix)
	for _, rule := range config.Rules {
		// 独立前缀规则必须覆盖全部临时对象，带额外筛选条件的规则无法保证回收。
		filter := strings.TrimSpace(rule.Filter.Raw)
		covers := rule.Filter.Prefix == prefix && filter == "<Prefix>"+prefix+"</Prefix>" || rule.LegacyPrefix == prefix && filter == ""
		if rule.Status == "Enabled" && rule.Days == 1 && covers {
			t.stagingVerifiedUntil = now.Add(time.Minute)
			return nil
		}
	}
	return command.ErrUnavailable
}

// ReadMediaUpload 有界读取临时对象。正式入库继续使用领域上传流程。
func (t *Tencent) ReadMediaUpload(ctx context.Context, key string, size int64) (_ []byte, err error) {
	defer t.complete("cos_direct_upload_read", time.Now(), &err)
	if !stagingKey.MatchString(key) || size <= 0 || size > t.maxObjectBytes {
		return nil, command.ErrInvalid
	}
	status, headers, data, err := t.request(ctx, http.MethodGet, t.objectURL(key), nil, nil, size)
	if err == nil && status == http.StatusNotFound {
		clear(data)
		return nil, command.ErrNotFound
	}
	if status == http.StatusOK && (errors.Is(err, errTencentResponseTooLarge) || err == nil && int64(len(data)) != size) {
		clear(data)
		return nil, command.ErrInvalid
	}
	if err != nil || status != http.StatusOK || headers.Get("x-cos-version-id") != "" {
		clear(data)
		return nil, command.ErrUnavailable
	}
	return data, nil
}
