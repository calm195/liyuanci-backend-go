package gateway

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
)

// TestAccountObjects 要求读取、版本检查和删除后确认均成功，不能把 204 或删除标记当作已清完。
func TestAccountObjects(t *testing.T) {
	const payload = "合成头像"
	const avatar = "avatars/b615e3f4-bc3e-4e63-b513-4d57a24adac0.png"
	version := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(payload)))
	for _, tc := range []struct {
		name, domain, state              string
		before, after                    int
		changed, marker, remove, success bool
	}{
		{name: "拒绝越域", domain: "wish"},
		{name: "已启用", domain: "avatar", state: "Enabled"},
		{name: "已暂停", domain: "avatar", state: "Suspended"},
		{name: "无权读取", domain: "avatar", before: 403},
		{name: "摘要错误", domain: "avatar", before: 200, changed: true},
		{name: "尚有内容", domain: "avatar", before: 200, after: 200, remove: true},
		{name: "核验无权", domain: "avatar", before: 200, after: 403, remove: true},
		{name: "仅有删除标记", domain: "avatar", before: 200, after: 404, remove: true, marker: true},
		{name: "确认删除", domain: "avatar", before: 200, after: 404, remove: true, success: true},
		{name: "回包丢失后重试", domain: "avatar", before: 404, after: 404, remove: true, success: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var deleted atomic.Bool
			client := testTencent(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Has("versioning") {
					state := ""
					if tc.state != "" {
						state = "<Status>" + tc.state + "</Status>"
					}
					fmt.Fprint(w, "<VersioningConfiguration>"+state+"</VersioningConfiguration>")
					return
				}
				if r.URL.Path != "/"+avatar {
					t.Error("越界对象")
					w.WriteHeader(403)
					return
				}
				switch r.Method {
				case http.MethodGet:
					if tc.before == 0 {
						t.Error("意外请求")
						w.WriteHeader(403)
						return
					}
					w.WriteHeader(tc.before)
					fmt.Fprint(w, payload)
					if tc.changed {
						fmt.Fprint(w, "内容已变更")
					}
				case http.MethodDelete:
					deleted.Store(true)
					w.WriteHeader(204)
				case http.MethodHead:
					if !deleted.Load() || tc.after == 0 {
						t.Error("核验顺序错误")
						w.WriteHeader(403)
						return
					}
					if tc.marker {
						w.Header().Set("x-cos-delete-marker", "true")
					}
					w.WriteHeader(tc.after)
				default:
					t.Error("意外请求")
				}
			})
			err := client.EraseAccountObject(context.Background(), tc.domain, avatar, version)
			if (err == nil) != tc.success || deleted.Load() != tc.remove {
				t.Fatalf("删除=%t，错误=%v", deleted.Load(), err)
			}
		})
	}
}

// TestAccountStagingObject 即使正式资源已写完，原始直传对象仍须独立删除且确认不存在。
func TestAccountStagingObject(t *testing.T) {
	const key = "media-staging/4cf59827c8e48c2167cb7d4e9dfb184b40cc02a73616c4da471d920bd324ad91"
	for _, status := range []int{http.StatusOK, http.StatusNotFound, http.StatusForbidden} {
		var deleted atomic.Bool
		client := testTencent(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Has("versioning") {
				fmt.Fprint(w, "<VersioningConfiguration/>")
				return
			}
			if r.URL.Path != "/"+key {
				t.Error("暂存对象越界")
			}
			switch r.Method {
			case http.MethodDelete:
				deleted.Store(true)
				w.WriteHeader(204)
			case http.MethodHead:
				if !deleted.Load() {
					t.Error("尚未删除就核验")
				}
				w.WriteHeader(status)
			default:
				t.Error("不应读取原图")
			}
		})
		if err := client.EraseAccountObject(context.Background(), "staging", key, ""); (err == nil) != (status == http.StatusNotFound) || !deleted.Load() {
			t.Errorf("暂存核验状态%d，错误%v", status, err)
		}
		if client.EraseAccountObject(context.Background(), "staging", key+"/x", "") == nil {
			t.Fatal("不规范临时键被接受")
		}
	}
}
