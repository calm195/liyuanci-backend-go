package contentquery

import (
	"context"

	"gorm.io/gorm"
)

type batchKey struct{}

// WithBatch 仅由服务装配按路由选择批量读取，不解析客户端开关。
func WithBatch(ctx context.Context) context.Context { return context.WithValue(ctx, batchKey{}, true) }

// BatchEnabled 判断当前入口是否选用批量读取。
func BatchEnabled(ctx context.Context) bool { return ctx.Value(batchKey{}) == true }

// Index 在调用方事务中读取一组具有唯一键的行。调用方仍须校验引用关系及版本。
func Index[K comparable, T any](query *gorm.DB, key func(T) K) (map[K]T, error) {
	var rows []T
	if err := query.Find(&rows).Error; err != nil {
		return nil, err
	}
	result := make(map[K]T, len(rows))
	for _, row := range rows {
		result[key(row)] = row
	}
	return result, nil
}
