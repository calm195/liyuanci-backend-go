package imageinput

import (
	"context"
	"io"
	"net/http"
)

// PNGObjects 保存并读取带完整性版本的不可变 PNG 对象。
type PNGObjects interface {
	PutOnce(context.Context, string, []byte) (string, error)
	Open(context.Context, string, string) (io.ReadCloser, error)
}

// ReadStoredPNG 有界读取已规范化的 PNG，并复核实际格式。
func ReadStoredPNG(ctx context.Context, objects PNGObjects, key, version string, maxBytes int64) ([]byte, error) {
	if objects == nil || key == "" || version == "" {
		return nil, ErrInvalid
	}
	reader, err := objects.Open(ctx, key, version)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil || int64(len(data)) > maxBytes || http.DetectContentType(data) != "image/png" {
		clear(data)
		return nil, ErrInvalid
	}
	return data, nil
}
