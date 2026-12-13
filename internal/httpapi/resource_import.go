package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
)

const (
	resourceImportPath      = "/api/v1/admin/resources/import"
	resourceImportFileLimit = 900 << 10
	resourceImportMediaType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
)

type resourceImporter interface {
	AuthorizeResourceImport(context.Context, string) error
	ResourceImportCategories(context.Context, string, string) ([]resourceplaza.ResourceImportCategory, error)
	PreviewResourceImport(context.Context, string, string, []resourceplaza.ResourceImportRow, []resourceplaza.ResourceImportChoice) (resourceplaza.ResourceImportPreview, error)
	CommitResourceImport(context.Context, string, string, string, []resourceplaza.ResourceImportRow, []resourceplaza.ResourceImportChoice, string, string) (resourceplaza.ResourceImportResult, error)
}

func registerResourceImport(router *gin.Engine, admin ResourcesAPI) {
	service, ok := admin.(resourceImporter)
	if !ok {
		return
	}
	router.GET(resourceImportPath+"/template", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		token, ok := bearer(c)
		if !ok {
			return
		}
		categories, err := service.ResourceImportCategories(c.Request.Context(), token, c.GetString("request_id"))
		if err != nil {
			resourceError(c, err)
			return
		}
		data, err := resourceImportTemplate(categories)
		if err != nil {
			resourceError(c, command.ErrInternal)
			return
		}
		c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "资料批量导入模板.xlsx"}))
		c.Data(http.StatusOK, resourceImportMediaType, data)
	})
	router.POST(resourceImportPath+"/preview", resourceImportUpload(service, false))
	router.POST(resourceImportPath+"/commit", resourceImportUpload(service, true))
}

func resourceImportUpload(service resourceImporter, commit bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		token, ok := bearer(c)
		if !ok {
			return
		}
		var key string
		if commit {
			key, ok = idempotency(c)
			if !ok {
				return
			}
		}
		ctx, rid := c.Request.Context(), c.GetString("request_id")
		// 在解析工作簿前通过岗位鉴权，领域提交时再次校验当前会话及权限。
		if err := service.AuthorizeResourceImport(ctx, token); err != nil {
			resourceError(c, err)
			return
		}
		upload, err := readResourceImportUpload(c.Request, commit)
		defer clear(upload.file)
		var oversized *http.MaxBytesError
		switch {
		case errors.As(err, &oversized):
			resourceHTTPError(c, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE")
			return
		case err != nil:
			resourceError(c, command.ErrInvalid)
			return
		}
		rows, err := parseResourceImportWorkbook(upload.file)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"code": http.StatusBadRequest, "message": err.Error(),
				"error_code": "RESOURCE_IMPORT_INVALID", "request_id": rid,
			})
			return
		}
		if !commit {
			preview, err := service.PreviewResourceImport(ctx, token, rid, rows, upload.choices)
			if err != nil {
				resourceError(c, err)
				return
			}
			adminResult(c, http.StatusOK, preview)
			return
		}
		result, err := service.CommitResourceImport(ctx, token, rid, key, rows, upload.choices, upload.previewToken, upload.mode)
		if errors.Is(err, resourceplaza.ErrResourceImportPreviewStale) {
			resourceHTTPError(c, http.StatusConflict, "RESOURCE_IMPORT_PREVIEW_STALE")
			return
		}
		if err != nil {
			resourceError(c, err)
			return
		}
		adminResult(c, http.StatusOK, result)
	}
}

type resourceImportUploadData struct {
	file         []byte
	choices      []resourceplaza.ResourceImportChoice
	previewToken string
	mode         string
}

func readResourceImportUpload(req *http.Request, commit bool) (out resourceImportUploadData, err error) {
	if len(req.Header.Values("Content-Type")) != 1 {
		return out, command.ErrInvalid
	}
	reader, err := req.MultipartReader()
	if err != nil {
		return out, err
	}
	seen := map[string]bool{}
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, err
		}
		name := part.FormName()
		if seen[name] {
			return out, command.ErrInvalid
		}
		seen[name] = true
		if name == "file" {
			if !strings.EqualFold(filepath.Ext(part.FileName()), ".xlsx") {
				return out, command.ErrInvalid
			}
			out.file, err = readResourceImportPart(part, resourceImportFileLimit)
			if err != nil {
				return out, err
			}
			continue
		}
		if part.FileName() != "" || (name != "choices" && (!commit || (name != "preview_token" && name != "mode"))) {
			return out, command.ErrInvalid
		}
		limit := int64(128)
		switch name {
		case "choices":
			limit = 64 << 10
		case "preview_token":
			limit = 1024
		}
		data, err := readResourceImportPart(part, limit)
		if err != nil {
			return out, err
		}
		switch name {
		case "choices":
			decoder := json.NewDecoder(bytes.NewReader(data))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&out.choices) != nil || decoder.Decode(new(any)) != io.EOF {
				return out, command.ErrInvalid
			}
		case "preview_token":
			out.previewToken = string(data)
		case "mode":
			out.mode = string(data)
		}
	}
	if len(out.file) == 0 || (commit && (out.previewToken == "" || out.mode == "")) {
		return out, command.ErrInvalid
	}
	return out, nil
}

func readResourceImportPart(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if int64(len(data)) > limit {
		clear(data)
		return nil, &http.MaxBytesError{Limit: limit}
	}
	return data, err
}
