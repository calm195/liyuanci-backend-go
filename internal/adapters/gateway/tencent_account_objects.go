package gateway

import (
	"context"
	"net/http"
	"time"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// EraseAccountObject 只接受本人私有命名空间。COS 应用版本为内容摘要，
// 已启动或暂停版本控制时，普通删除和 404 均不足以断言不存在历史版本。
func (t *Tencent) EraseAccountObject(ctx context.Context, domain, key, version string) (err error) {
	defer t.complete("cos_account_cleanup", time.Now(), &err)
	if !imageinput.IsAccountObjectKey(domain, key) {
		return command.ErrInvalid
	}
	if err = t.requireUnversioned(ctx); err != nil {
		return err
	}
	// 预约或已转换的旧密文副本可能没有可比摘要，所有权已由业务清单核验。
	if version != "" && !(domain == "student_card" && version == "pending") {
		switch t.VerifyStoredObject(ctx, key, version) {
		case "verified", "missing":
		default:
			return command.ErrUnavailable
		}
	}
	if err = t.removeImageObject(ctx, key); err != nil {
		return err
	}
	status, headers, body, err := t.request(ctx, http.MethodHead, t.objectURL(key), nil, nil, 8192)
	clear(body)
	if err != nil || status != http.StatusNotFound || headers.Get("x-cos-version-id") != "" || headers.Get("x-cos-delete-marker") != "" {
		return command.ErrUnavailable
	}
	return t.requireUnversioned(ctx)
}
