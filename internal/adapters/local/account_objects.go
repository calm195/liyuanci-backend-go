package local

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// EraseAccountObject 仅供隔离集成本机对象。目录丢失或不可访问不能视为对象已删除。
func (o *Objects) EraseAccountObject(ctx context.Context, domain, key, version string) (err error) {
	defer completed(o.Logger, "account_cleanup", time.Now(), &err)
	if !imageinput.IsAccountObjectKey(domain, key) || o.Root == "" {
		return command.ErrInvalid
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	path := o.path(key)
	if info, failure := os.Lstat(path); failure == nil {
		if !info.Mode().IsRegular() {
			return command.ErrUnavailable
		}
		if version != "" && !(domain == "student_card" && version == "pending") {
			reader, e := o.Open(ctx, key, strings.TrimPrefix(version, "sha256:"))
			if e != nil {
				return command.ErrUnavailable
			}
			if e = reader.Close(); e != nil {
				return command.ErrUnavailable
			}
		}
	} else if !errors.Is(failure, os.ErrNotExist) {
		return command.ErrUnavailable
	}
	if err = o.removePrivateObject(key); err != nil {
		return err
	}
	if _, failure := os.Lstat(path); !errors.Is(failure, os.ErrNotExist) {
		return command.ErrUnavailable
	}
	return ctx.Err()
}
