package guide

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// ImageMaxBytes 沿用已有内容配图的上传预算。
const ImageMaxBytes = 4 << 20

var uploadBudget = imageinput.NewContentImageBudget()

// Image 是当前授权范围下的配图状态和三种规格地址。
type Image struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	ThumbnailURL string `json:"thumbnail_url"`
	PreviewURL   string `json:"preview_url"`
	OriginalURL  string `json:"original_url"`
}

func projectImage(id, status, scope string) Image {
	root := "/api/v1/guide-images/" + id + "/"
	return Image{ID: id, Status: status, ThumbnailURL: root + "thumbnail" + scope,
		PreviewURL: root + "preview" + scope, OriginalURL: root + "original" + scope}
}

type imageAvailability struct {
	ID, Status string
	Usable     bool
}

func guideImageAvailability(db *gorm.DB, owner string, ids []string, lock bool) (map[string]imageAvailability, error) {
	available := make(map[string]imageAvailability, len(ids))
	if len(ids) == 0 {
		return available, nil
	}
	q := db.Model(&entity.CommunityGuideImage{}).
		Select(`id, status, octet_length(original)>0 AND octet_length(preview)>0 AND octet_length(thumbnail)>0 AS usable`).
		Where("id IN ? AND owner_id=?", ids, owner)
	if lock {
		q = q.Order("id").Clauses(clause.Locking{Strength: "SHARE"})
	}
	var rows []imageAvailability
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, image := range rows {
		available[image.ID] = image
	}
	return available, nil
}

func imageProjections(ids []string, available map[string]imageAvailability, scope string) []Image {
	out := make([]Image, 0, len(ids))
	for _, id := range ids {
		if image := available[id]; image.Usable && (scope == "" || image.Status == "ready") {
			out = append(out, projectImage(id, image.Status, scope))
		}
	}
	return out
}

func guideImageBlockers(ids []string, doc guideDocument, available map[string]imageAvailability, ready bool) []command.LocatedRejection {
	out := []command.LocatedRejection{}
	for position, id := range ids {
		image := available[id]
		code := ""
		switch {
		case !image.Usable:
			code = "GUIDE_IMAGE_INVALID"
		case ready && image.Status == "scanning":
			code = "GUIDE_IMAGE_SCANNING"
		case ready && image.Status == "failed":
			code = "GUIDE_IMAGE_FAILED"
		case ready && image.Status == "rejected":
			code = "GUIDE_IMAGE_REJECTED"
		}
		if code != "" {
			block, referenced := doc.firstReferences[id]
			item := guideRejection(code, nil, new(position))
			if referenced {
				item.BlockIndex = &block
			}
			out = append(out, *item)
		}
	}
	return out
}

// UploadImage 保存规范化配图，在短事务提交后预约微信审核。
func (s *Service) UploadImage(ctx context.Context, token, key, rid, media string, raw []byte) (out Image, err error) {
	if s.image == nil {
		return out, command.ErrUnavailable
	}
	var timings imageinput.ContentImageTimings
	upload, err := uploadBudget.Normalize(ctx, bytes.NewReader(raw), media, ImageMaxBytes, &timings)
	if err != nil {
		return out, err
	}
	defer upload.Clear()
	thumbnail, _, err := imageinput.Display(upload.Data, 720, false)
	if err != nil {
		return out, err
	}
	defer clear(thumbnail)
	preview, _, err := imageinput.Display(upload.Data, 1600, false)
	if err != nil {
		return out, err
	}
	defer clear(preview)
	if len(preview) > ImageMaxBytes {
		clear(preview)
		preview, _, err = imageinput.Display(upload.Data, 800, false)
		if err != nil {
			return out, err
		}
		defer clear(preview)
	}
	readResult := func(tx *command.Tx, ref string) error {
		var row entity.CommunityGuideImage
		if err := tx.DB().Select("id,status").Where("id=? AND owner_id=?", ref, tx.Actor().ID).Take(&row).Error; err != nil {
			return missing(err)
		}
		out = projectImage(row.ID, row.Status, "")
		return nil
	}
	digest := sha256.Sum256(raw)
	d := mutation{token: token, key: key, rid: rid, method: "POST", path: "/guide-images", kind: "image.upload", request: digest,
		apply: func(tx *command.Tx) (string, error) {
			row := entity.CommunityGuideImage{
				ID: uuid.NewString(), OwnerID: tx.Actor().ID, Media: upload.Media, Original: upload.Data,
				Preview: preview, Thumbnail: thumbnail, Status: "scanning", CreatedAt: tx.Now(),
			}
			return row.ID, tx.DB().Create(&row).Error
		}, resolve: readResult}
	if err := s.execute(ctx, d); err != nil {
		return Image{}, err
	}
	return s.OwnImage(ctx, token, rid, out.ID)
}

const guideImageReviewTimeout = 45 * time.Minute

// OwnImage 读取审核状态，首次上传或存量未预约图片会开始审核。
func (s *Service) OwnImage(ctx context.Context, token, rid, id string) (Image, error) {
	return s.ownImage(ctx, token, rid, id, false)
}

// RetryImage 由所有者在原资源上重试未完成的图片审核。
func (s *Service) RetryImage(ctx context.Context, token, rid, id string) (Image, error) {
	return s.ownImage(ctx, token, rid, id, true)
}

func (s *Service) ownImage(ctx context.Context, token, rid, id string, retry bool) (Image, error) {
	owner, err := s.student(ctx, token, rid)
	if err != nil {
		return Image{}, err
	}
	if !validID(id) {
		return Image{}, command.ErrNotFound
	}
	db := s.db.WithContext(ctx)
	var row entity.CommunityGuideImage
	read := func(columns ...string) error {
		return missing(db.Select(columns).Where("id=? AND owner_id=?", id, owner).Take(&row).Error)
	}
	if err := read("id", "status"); err != nil {
		return Image{}, missing(err)
	}
	if row.Status != "scanning" && row.Status != "failed" || s.image == nil {
		return projectImage(id, row.Status, ""), nil
	}
	// 定时读取仅标记超时。由作者明确重试，再提交新的供应商预约。
	if err := db.Model(&entity.CommunityGuideImage{}).Where("id=? AND owner_id=?", id, owner).
		Where("status='scanning' AND review_started_at < now() - (? * interval '1 second')", guideImageReviewTimeout.Seconds()).
		Update("status", "failed").Error; err != nil {
		return Image{}, err
	}
	attempt := uuid.NewString()
	eligible := "status='scanning' AND review_attempt IS NULL"
	if retry {
		eligible = "status='failed' OR (status='scanning' AND review_attempt IS NULL)"
	}
	claimed := db.Model(&entity.CommunityGuideImage{}).Where("id=? AND owner_id=?", id, owner).Where("(" + eligible + ")").Updates(map[string]any{
		"status": "scanning", "review_attempt": attempt, "review_started_at": gorm.Expr("now()"), "review_trace": nil,
	})
	if claimed.Error != nil {
		return Image{}, claimed.Error
	}
	if claimed.RowsAffected == 0 {
		if err := read("id", "status"); err != nil {
			return Image{}, missing(err)
		}
		return projectImage(id, row.Status, ""), nil
	}
	if err := read("id", "status", "original"); err != nil {
		return Image{}, missing(err)
	}
	defer clear(row.Original)
	status := "ready"
	err = s.image(ctx, owner, "guide:"+id+":"+attempt, 3, row.Original)
	switch {
	case errors.Is(err, command.ErrMediaReviewPending):
		status = "scanning"
	case errors.Is(err, command.ErrContentViolation), errors.Is(err, command.ErrContentReview):
		status = "rejected"
	case err != nil:
		status = "failed"
	}
	if status != "scanning" {
		if failure := db.Model(&entity.CommunityGuideImage{}).
			Where("id=? AND owner_id=? AND review_attempt=? AND status='scanning'", id, owner, attempt).
			Update("status", status).Error; failure != nil {
			return Image{}, failure
		}
	}
	if err := read("id", "status"); err != nil {
		return Image{}, missing(err)
	}
	return projectImage(id, row.Status, ""), nil
}

// BindImageReview 持久化回调归属，只有当前预约可以绑定供应商追踪号。
func BindImageReview(ctx context.Context, db *gorm.DB, owner, id, attempt, trace string) error {
	return db.WithContext(ctx).Model(&entity.CommunityGuideImage{}).
		Where("id=? AND owner_id=? AND review_attempt=? AND status='scanning' AND review_trace IS NULL", id, owner, attempt).
		Update("review_trace", trace).Error
}

// RecordImageReview 根据持久化的供应商追踪号写入结果，并回报该追踪号是否属于当前图片。
func RecordImageReview(ctx context.Context, db *gorm.DB, trace, decision string) (bool, error) {
	state := "failed"
	switch decision {
	case "pass":
		state = "ready"
	case "review", "risky":
		state = "rejected"
	}
	result := db.WithContext(ctx).Model(&entity.CommunityGuideImage{}).
		Where("review_trace=? AND status='scanning'", trace).
		Update("status", state)
	if result.Error != nil || result.RowsAffected > 0 {
		return result.RowsAffected == 1, result.Error
	}
	var count int64
	err := db.WithContext(ctx).Model(&entity.CommunityGuideImage{}).Where("review_trace=?", trace).Count(&count).Error
	return count == 1, err
}

// ReadImage 复核当前公开版、本人的资源或精确审核任务后才读取内容规格。
func (s *Service) ReadImage(ctx context.Context, token, rid, id, variant, guideID, attemptID string) ([]byte, error) {
	if !validID(id) || guideID != "" && attemptID != "" || !slices.Contains([]string{"original", "thumbnail", "preview"}, variant) {
		return nil, command.ErrNotFound
	}
	var result []byte
	read := func(db *gorm.DB, owner string, approvedOnly bool) error {
		var found entity.CommunityGuideImage
		q := db.Where("id=?", id).Select("id", variant)
		if owner != "" {
			q = q.Where("owner_id=?", owner)
		}
		if approvedOnly {
			q = q.Where("status='ready'")
		}
		if err := q.Take(&found).Error; err != nil {
			return missing(err)
		}
		switch variant {
		case "thumbnail":
			result = found.Thumbnail
		case "preview":
			result = found.Preview
		case "original":
			result = found.Original
		}
		if len(result) == 0 {
			return command.ErrNotFound
		}
		return nil
	}
	var err error
	switch {
	case guideID != "":
		if !validID(guideID) {
			return nil, command.ErrNotFound
		}
		db := s.db.WithContext(ctx)
		err = db.Transaction(func(db *gorm.DB) error {
			row, err := guideRow(db, guideID, "", true, false)
			if err != nil {
				return err
			}
			attempt, err := governancePublishedAttempt(db, row)
			if err != nil {
				return err
			}
			if !slices.Contains(attempt.ImageIDs, id) {
				return command.ErrNotFound
			}
			return read(db, row.OwnerID, true)
		}, publicReadSnapshot)
	case attemptID != "":
		err = s.adminRead(ctx, token, "review", "", func(db *gorm.DB, _ command.Actor) error {
			row, err := attemptRow(db, attemptID, false)
			if err != nil {
				return err
			}
			guide, err := guideRow(db, row.GuideID, "", false, false)
			if err != nil {
				return err
			}
			if !slices.Contains(row.ImageIDs, id) {
				return command.ErrNotFound
			}
			return read(db, guide.OwnerID, true)
		}, adminReadSnapshot)
	default:
		owner, failure := s.student(ctx, token, rid)
		if failure != nil {
			return nil, failure
		}
		err = read(s.db.WithContext(ctx), owner, false)
	}
	return result, err
}

// ReadGovernanceImage 在同一条查询中检查当前已审版本的图片成员关系。
func (s *Service) ReadGovernanceImage(ctx context.Context, token, guideID, imageID, variant string) (data []byte, err error) {
	if !validID(guideID) || !validID(imageID) || (variant != "preview" && variant != "original") {
		return nil, command.ErrNotFound
	}
	err = s.adminRead(ctx, token, "governance", "", func(db *gorm.DB, _ command.Actor) error {
		var image entity.CommunityGuideImage
		err := db.Table("public.community_guide_images AS image").
			Joins("JOIN public.community_guides AS guide ON guide.id = ? AND guide.owner_id = image.owner_id", guideID).
			Joins("JOIN public.accounts AS owner ON owner.id = guide.owner_id AND owner.lifecycle = 'active'").
			Joins("JOIN public.community_guide_attempts AS attempt ON attempt.id = guide.public_attempt AND attempt.guide_id = guide.id").
			Where("image.id = ? AND image.status = 'ready' AND guide.status <> 'deleted' AND attempt.status = 'approved'", imageID).
			Where("attempt.image_ids @> jsonb_build_array(CAST(? AS text))", imageID).
			Select("image." + variant).Take(&image).Error
		if err != nil {
			return missing(err)
		}
		data = image.Preview
		if variant == "original" {
			data = image.Original
		}
		if len(data) == 0 {
			return command.ErrNotFound
		}
		return nil
	}, adminReadSnapshot)
	return
}
