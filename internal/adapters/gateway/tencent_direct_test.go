package gateway

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

func TestTencentDirectUploadPolicy(t *testing.T) {
	key := "media-staging/" + strings.Repeat("a", 64)
	const body = "staged file bytes"
	testCases := []struct {
		name, filter, versioning string
		allowed                  bool
	}{
		{"dedicated_prefix", "<Prefix>preview/media-staging/</Prefix>", "", true},
		{"broader_prefix", "<Prefix>preview/</Prefix>", "", false},
		{"extra_condition", "<Prefix>preview/media-staging/</Prefix><Tag><Key>color</Key><Value>blue</Value></Tag>", "", false},
		{"versioned", "<Prefix>preview/media-staging/</Prefix>", "<Status>Enabled</Status>", false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			client := testTencent(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("预约或确认发出了写请求 %s", r.Method)
				}
				switch {
				case r.URL.Query().Has("versioning"):
					fmt.Fprintf(w, "<VersioningConfiguration>%s</VersioningConfiguration>", tc.versioning)
				case r.URL.Query().Has("lifecycle"):
					fmt.Fprintf(w, "<LifecycleConfiguration><Rule><Filter>\n%s\n</Filter><Status>Enabled</Status><Expiration><Days>1</Days></Expiration></Rule></LifecycleConfiguration>", tc.filter)
				case r.URL.Path == "/preview/"+key:
					fmt.Fprint(w, body)
				default:
					http.NotFound(w, r)
				}
			})
			client.objectPrefix = "preview"
			ctx := context.Background()
			now := time.Unix(1700000000, 0)
			origin, fields, err := client.MediaUploadPolicy(ctx, key, int64(len(body)), now, now.Add(5*time.Minute))
			if !tc.allowed {
				if !errors.Is(err, command.ErrUnavailable) || origin != "" || fields != nil {
					t.Fatal("未满足生命周期或版本限制时仍签发了表单")
				}
				return
			}
			policy, e := base64.StdEncoding.DecodeString(fields["policy"])
			if err != nil || e != nil || origin != "https://private-test-1234567890.cos.ap-shanghai.myqcloud.com" ||
				fields["key"] != "preview/"+key || fields["acl"] != "private" || fields["x-cos-forbid-overwrite"] != "true" ||
				fields["q-key-time"] != "1700000000;1700000300" || len(fields["q-signature"]) != 40 ||
				!strings.Contains(string(policy), `["content-length-range",17,17]`) ||
				!strings.Contains(string(policy), `{"key":"preview/`+key+`"}`) ||
				!strings.Contains(string(policy), `{"acl":"private"}`) ||
				!strings.Contains(string(policy), `{"x-cos-forbid-overwrite":"true"}`) {
				t.Fatal("临时对象、长度或表单授权约束错误", err)
			}
			payload, err := client.ReadMediaUpload(ctx, key, int64(len(body)))
			if err != nil || string(payload) != body {
				t.Fatal("合法临时对象读回失败", err)
			}
			if _, err := client.ReadMediaUpload(ctx, key, int64(len(body)-1)); !errors.Is(err, command.ErrInvalid) {
				t.Fatal("允许回读与预约长度不符的临时对象", err)
			}
			if _, err := client.ReadMediaUpload(ctx, key, int64(len(body)+1)); !errors.Is(err, command.ErrInvalid) {
				t.Fatal("允许回读小于预约长度的临时对象", err)
			}
		})
	}
}
