package resourceplaza

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

const (
	// ResourceImportMaxRows 是每批允许处理的非空记录数。
	ResourceImportMaxRows = 200
	resourceImportScope   = "POST /admin/resources/import/commit"
	resourceImportTTL     = 30 * time.Minute
)

// ErrResourceImportPreviewStale 表示确认前的预览已过期或目录发生变更。
var ErrResourceImportPreviewStale = errors.New("资源导入预览已失效")

// ResourceImportRow 是预览和提交共用的工作表记录，行号为 Excel 原始行号。
type ResourceImportRow struct {
	RowNumber      int    `json:"row_number"`
	Title          string `json:"title"`
	Category       string `json:"category"`
	Description    string `json:"description"`
	DownloadURL    string `json:"download_url"`
	ExtractionCode string `json:"extraction_code"`
	Course         string `json:"course"`
	CourseType     string `json:"course_type"`
	Teacher        string `json:"teacher"`
	Kind           string `json:"kind"`
}

// ResourceImportChoice 保存运营在预览中对重名或缺失课程类型作出的选择。
type ResourceImportChoice struct {
	RowNumber  int    `json:"row_number"`
	CourseID   string `json:"course_id,omitempty"`
	OfferingID string `json:"offering_id,omitempty"`
	CourseType string `json:"course_type,omitempty"`
}

// ResourceImportIssue 指明某一行需要修正的列或预览选择。
type ResourceImportIssue struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// ResourceImportOption 是一条可选的课程或开课及其核对标签。
type ResourceImportOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// ResourceImportPreviewRow 是一行的校验结果和确认前可核对的归属。
type ResourceImportPreviewRow struct {
	RowNumber       int                    `json:"row_number"`
	Title           string                 `json:"title"`
	Category        string                 `json:"category"`
	Course          string                 `json:"course"`
	Teacher         string                 `json:"teacher"`
	CourseType      string                 `json:"course_type,omitempty"`
	Kind            string                 `json:"kind,omitempty"`
	NewCategory     bool                   `json:"new_category"`
	NewCourse       bool                   `json:"new_course"`
	MatchedCourse   string                 `json:"matched_course,omitempty"`
	MatchedOffering string                 `json:"matched_offering,omitempty"`
	Issues          []ResourceImportIssue  `json:"issues"`
	CourseOptions   []ResourceImportOption `json:"course_options"`
	OfferingOptions []ResourceImportOption `json:"offering_options"`
	NeedsCourseType bool                   `json:"needs_course_type"`
}

// ResourceImportPreview 返回预览结果。只有全部行可提交时才签发令牌。
type ResourceImportPreview struct {
	PreviewToken string                     `json:"preview_token"`
	Rows         []ResourceImportPreviewRow `json:"rows"`
}

// ResourceImportResult 是提交回执，资料 ID 按工作表出现顺序排列。
type ResourceImportResult struct {
	Count       int      `json:"count"`
	Mode        string   `json:"mode"`
	ResourceIDs []string `json:"resource_ids"`
}

// ResourceImportCategory 是空白模板中的当前启用分类。
type ResourceImportCategory struct {
	Name     string `json:"name"`
	IsCourse bool   `json:"is_course"`
}

type resourceImportRequest struct {
	Rows    []ResourceImportRow
	Choices map[int]ResourceImportChoice
}

func makeResourceImportRequest(rows []ResourceImportRow, choices []ResourceImportChoice) (resourceImportRequest, error) {
	if len(rows) == 0 || len(rows) > ResourceImportMaxRows || len(choices) > len(rows) {
		return resourceImportRequest{}, command.ErrInvalid
	}
	prev := 1
	lines := make(map[int]bool, len(rows))
	for _, row := range rows {
		if row.RowNumber <= prev || row.RowNumber > 1048576 {
			return resourceImportRequest{}, command.ErrInvalid
		}
		prev = row.RowNumber
		lines[prev] = true
	}
	request := resourceImportRequest{Rows: rows, Choices: make(map[int]ResourceImportChoice, len(choices))}
	for _, choice := range choices {
		if !lines[choice.RowNumber] || request.Choices[choice.RowNumber].RowNumber != 0 {
			return resourceImportRequest{}, command.ErrInvalid
		}
		var err error
		if choice.CourseID != "" {
			choice.CourseID, err = ID(choice.CourseID)
			if err != nil {
				return resourceImportRequest{}, err
			}
		}
		if choice.OfferingID != "" {
			choice.OfferingID, err = ID(choice.OfferingID)
			if err != nil {
				return resourceImportRequest{}, err
			}
		}
		request.Choices[choice.RowNumber] = choice
	}
	return request, nil
}

type resourceImportToken struct {
	AdminID string
	Request [32]byte
	Plan    [32]byte
	Expires int64
}

func resourceImportDigest(value any) [32]byte {
	raw, _ := json.Marshal(value)
	defer clear(raw)
	return sha256.Sum256(raw)
}

func (s *Service) resourceImportSignature(payload []byte) []byte {
	mac := hmac.New(sha256.New, s.cfg.Key)
	_, _ = mac.Write([]byte("resource-plaza.import.preview.v1\x00"))
	_, _ = mac.Write(payload)
	return mac.Sum(nil)
}

func (s *Service) signResourceImport(a actor, request [32]byte, plan []resourceImportPlanRow) string {
	payload, _ := json.Marshal(resourceImportToken{
		AdminID: a.ID,
		Request: request,
		Plan:    resourceImportDigest(plan),
		Expires: a.Now.Add(resourceImportTTL).Unix(),
	})
	return base64.RawURLEncoding.EncodeToString(payload) + "." +
		base64.RawURLEncoding.EncodeToString(s.resourceImportSignature(payload))
}

func (s *Service) openResourceImportToken(a actor, request [32]byte, value string) (resourceImportToken, error) {
	var token resourceImportToken
	raw, mac, ok := strings.Cut(value, ".")
	if !ok || len(value) > 1024 {
		return token, command.ErrInvalid
	}
	payload, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return token, command.ErrInvalid
	}
	sig, err := base64.RawURLEncoding.DecodeString(mac)
	if err != nil || !hmac.Equal(sig, s.resourceImportSignature(payload)) ||
		json.Unmarshal(payload, &token) != nil || token.AdminID != a.ID || token.Request != request {
		return resourceImportToken{}, command.ErrInvalid
	}
	if a.Now.Unix() >= token.Expires {
		return resourceImportToken{}, ErrResourceImportPreviewStale
	}
	return token, nil
}

// AuthorizeResourceImport 在接收和解析工作簿前复核资料运营权限。
func (s *Service) AuthorizeResourceImport(ctx context.Context, token string) error {
	return s.transaction(ctx, token, true, false, func(*gorm.DB, actor) error { return nil })
}

// ResourceImportCategories 读取模板分类，不调用分页列表，以免遗漏可用分类。
func (s *Service) ResourceImportCategories(ctx context.Context, token, rid string) (out []ResourceImportCategory, err error) {
	defer s.done("import.categories", rid, time.Now(), &err)
	err = s.transaction(ctx, token, true, false, func(db *gorm.DB, _ actor) error {
		out = make([]ResourceImportCategory, 0)
		return db.Model(&entity.ResourceCategory{}).
			Select("name", "is_course").
			Where("enabled").
			Order("sort_order, name_key, id").
			Scan(&out).Error
	})
	return out, err
}

// PreviewResourceImport 在一个只读业务快照中解析当前目录；不会新增资料或目录记录。
func (s *Service) PreviewResourceImport(ctx context.Context, token, rid string, rows []ResourceImportRow, choices []ResourceImportChoice) (out ResourceImportPreview, err error) {
	defer s.done("import.preview", rid, time.Now(), &err)
	request, err := makeResourceImportRequest(rows, choices)
	if err != nil {
		return out, err
	}
	digest := resourceImportDigest(request)
	err = s.transaction(ctx, token, true, false, func(db *gorm.DB, a actor) error {
		plan, e := planResourceImport(db, request)
		if e != nil {
			return e
		}
		out = ResourceImportPreview{Rows: make([]ResourceImportPreviewRow, 0, len(plan))}
		for _, row := range plan {
			out.Rows = append(out.Rows, row.Preview)
		}
		if resourceImportReady(plan) {
			out.PreviewToken = s.signResourceImport(a, digest, plan)
		}
		return nil
	})
	return out, err
}

func importResourceResult(batch uuid.UUID, mode string, rows []ResourceImportRow) ResourceImportResult {
	out := ResourceImportResult{
		Mode:        mode,
		Count:       len(rows),
		ResourceIDs: make([]string, 0, len(rows)),
	}
	for _, row := range rows {
		ref := []byte("resource-import-row/" + strconv.Itoa(row.RowNumber))
		out.ResourceIDs = append(out.ResourceIDs, uuid.NewSHA1(batch, ref).String())
	}
	return out
}

// CommitResourceImport 在同一事务中重验预览和权限，再保存新增目录、资料、审计及回执。
func (s *Service) CommitResourceImport(ctx context.Context, token, rid, key string, rows []ResourceImportRow, choices []ResourceImportChoice, previewToken, mode string) (out ResourceImportResult, err error) {
	defer s.done("import.commit", rid, time.Now(), &err)
	if (mode != "draft" && mode != "publish") || key == "" || len(key) > 128 ||
		strings.ContainsFunc(key, func(r rune) bool { return r < 33 || r > 126 }) {
		return out, command.ErrInvalid
	}
	request, err := makeResourceImportRequest(rows, choices)
	if err != nil {
		return out, err
	}
	digest := resourceImportDigest(request)
	writeDigest := resourceImportDigest(struct {
		Request [32]byte
		Mode    string
	}{digest, mode})
	keyDigest := sha256.Sum256([]byte(key))
	err = s.transaction(ctx, token, true, true, func(db *gorm.DB, a actor) error {
		var receipt entity.CommandReceipt
		e := db.Where(
			"actor_kind='admin' AND actor_id=? AND command_kind=? AND key_hash=?",
			a.ID, resourceImportScope, keyDigest[:],
		).Take(&receipt).Error
		// 主体锁已串行同一管理员的提交。即使旧预览失效，同键仍可以核实先前结果。
		if e == nil {
			if !hmac.Equal(receipt.RequestHash, writeDigest[:]) {
				return command.ErrIdempotencyConflict
			}
			batch, parseErr := uuid.Parse(receipt.ResultRef)
			if parseErr != nil {
				return command.ErrInternal
			}
			out = importResourceResult(batch, mode, rows)
			return nil
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		confirmed, e := s.openResourceImportToken(a, digest, previewToken)
		if e != nil {
			return e
		}
		// 目录锁先于分类集合锁，与已有目录写入及分类改名锁序一致。
		if e = db.Exec("SELECT pg_advisory_xact_lock(624109181)").Error; e != nil {
			return e
		}
		if e = db.Exec("SELECT pg_advisory_xact_lock(624109180)").Error; e != nil {
			return e
		}
		plan, e := planResourceImport(db, request)
		if e != nil {
			return e
		}
		if !resourceImportReady(plan) || confirmed.Plan != resourceImportDigest(plan) {
			return ErrResourceImportPreviewStale
		}
		batch := uuid.New()
		result := importResourceResult(batch, mode, rows)
		if e = s.applyResourceImport(db, a, plan, result); e != nil {
			return e
		}
		receipt = entity.CommandReceipt{
			ActorKind:      "admin",
			ActorID:        a.ID,
			CommandKind:    resourceImportScope,
			KeyHash:        keyDigest[:],
			RequestHash:    writeDigest[:],
			ResultRef:      batch.String(),
			LifecycleBound: true,
			ExpiresAt:      a.Now.Add(24 * time.Hour),
		}
		if e = db.Create(&receipt).Error; e != nil {
			return e
		}
		out = result
		return nil
	})
	if err != nil {
		return ResourceImportResult{}, err
	}
	return out, nil
}
