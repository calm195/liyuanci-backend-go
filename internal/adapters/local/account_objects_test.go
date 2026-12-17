package local

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

func TestAccountObjects(t *testing.T) {
	ctx := context.Background()
	o := &Objects{Root: t.TempDir(), Logger: zap.NewNop()}
	key := uuid.NewString()
	version, err := o.PutOnce(ctx, key, []byte("合成学生卡"))
	if err != nil {
		t.Fatal(err)
	}
	if o.EraseAccountObject(ctx, "avatar", key, version) == nil || o.EraseAccountObject(ctx, "student_card", key, "错误版本") == nil {
		t.Fatal("拒绝跨域或错误版本")
	}
	if _, err = os.Stat(o.path(key)); err != nil {
		t.Fatal("匹配失败误删对象")
	}
	for range 2 {
		if err = o.EraseAccountObject(ctx, "student_card", key, version); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = os.Stat(o.path(key)); !os.IsNotExist(err) {
		t.Fatal("对象仍在")
	}
	o.Root += "/missing"
	if o.EraseAccountObject(ctx, "student_card", key, version) == nil {
		t.Fatal("存储目录缺失被当成成功")
	}
}
