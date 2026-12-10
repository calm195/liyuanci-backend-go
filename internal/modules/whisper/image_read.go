package whisper

import (
	"context"
	"io"
	"slices"
	"strconv"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

type mediaProjectionKey struct{}

// WithMediaProjection 仅为协商媒体版本的请求添加图片字段。
func WithMediaProjection(ctx context.Context) context.Context {
	return context.WithValue(ctx, mediaProjectionKey{}, true)
}

func mediaProjection(ctx context.Context) bool {
	return ctx.Value(mediaProjectionKey{}) == true
}

func ownerImage(id string, position int16, state string) Image {
	return Image{ID: id, Position: position, URL: "/api/v1/me/whispers/images/" + id, ScanState: state}
}

func publicImage(postID string, version int64, image Image) Image {
	image.URL = "/api/v1/whispers/posts/" + postID + "/images/" + strconv.FormatInt(version, 10) + "/" + image.ID
	return image
}

// ImageRefs 读取精确版本的关联，调用者需先验证读取该版本的权限。
func ImageRefs(ctx context.Context, db *gorm.DB, id string, version int64) ([]entity.WhisperVersionImage, error) {
	var out []entity.WhisperVersionImage
	err := db.WithContext(ctx).Where("post_id=? AND content_version=?", id, version).Order("position").Find(&out).Error
	return out, err
}

func bindImages(ctx context.Context, db *gorm.DB, id string, version int64, owner string, ids []string) error {
	if ids == nil && version > 1 {
		refs, e := ImageRefs(ctx, db, id, version-1)
		if e != nil {
			return e
		}
		for _, ref := range refs {
			ids = append(ids, ref.ImageID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if len(ids) > 3 {
		return command.ErrInvalid
	}
	for _, image := range ids {
		if !ValidID(image) {
			return command.ErrInvalid
		}
	}
	var rows []entity.WhisperImage
	if e := db.WithContext(ctx).Where("id IN ? AND owner_id=? AND installed_at IS NOT NULL AND cleanup_started_at IS NULL AND removed_at IS NULL", ids, owner).
		Order("id").Clauses(clause.Locking{Strength: "UPDATE"}).Find(&rows).Error; e != nil {
		return e
	}
	if len(rows) != len(ids) {
		return command.ErrInvalid
	}
	var other int64
	if e := db.WithContext(ctx).Model(&entity.WhisperVersionImage{}).Where("image_id IN ? AND post_id<>?", ids, id).Count(&other).Error; e != nil {
		return e
	}
	if other != 0 {
		return command.ErrInvalid
	}
	for i, image := range ids {
		ref := entity.WhisperVersionImage{PostID: id, ContentVersion: version, ImageID: image, Position: int16(i)}
		if e := db.WithContext(ctx).Create(&ref).Error; e != nil {
			return e
		}
	}
	return nil
}

// VerifyReviewImages 在正文发布前复核全部关联的本版本图片。
func VerifyReviewImages(ctx context.Context, db *gorm.DB, id string, version int64) error {
	state, err := ReviewImageState(ctx, db, id, version)
	if err == nil && state != "approved" {
		err = command.ErrConflict
	}
	return err
}

// ReviewImageState 按提交版本聚合图片状态，缺失或失权的附件无法放行。
func ReviewImageState(ctx context.Context, db *gorm.DB, id string, version int64) (string, error) {
	var state string
	err := db.WithContext(ctx).Raw(`SELECT CASE
		WHEN bool_or(i.scan_state='rejected') THEN 'rejected'
		WHEN bool_or(i.id IS NULL OR i.installed_at IS NULL OR i.cleanup_started_at IS NOT NULL OR i.removed_at IS NOT NULL
			OR (i.scan_state='pending' AND i.installed_at<=statement_timestamp()-interval '35 minutes')) THEN 'expired'
		WHEN bool_or(i.scan_state='pending') THEN 'pending'
		ELSE 'approved' END
		FROM public.whisper_version_images r LEFT JOIN public.whisper_images i ON i.id=r.image_id
		WHERE r.post_id=? AND r.content_version=?`, id, version).Scan(&state).Error
	return state, err
}

// ProjectedImages returns ordered media after the caller authorizes this version.
func ProjectedImages(ctx context.Context, db *gorm.DB, id string, version int64, public bool) ([]Image, error) {
	var refs []struct {
		ImageID   string
		Position  int16
		ScanState string
	}
	e := db.WithContext(ctx).Table("public.whisper_version_images r").
		Select("r.image_id,r.position,CASE WHEN i.scan_state='pending' AND i.installed_at<=statement_timestamp()-interval '35 minutes' THEN 'rejected' ELSE i.scan_state END AS scan_state").
		Joins("JOIN public.whisper_images i ON i.id=r.image_id").
		Where("r.post_id=? AND r.content_version=?", id, version).Order("r.position").Scan(&refs).Error
	if e != nil {
		return nil, e
	}
	out := make([]Image, 0, len(refs))
	for _, ref := range refs {
		v := ownerImage(ref.ImageID, ref.Position, ref.ScanState)
		if public {
			v = publicImage(id, version, v)
		}
		out = append(out, v)
	}
	return out, nil
}

// 仅为当前页已通过公开可见性检查的精确版本批量投影附件。
func projectPublicListImages(ctx context.Context, db *gorm.DB, posts []PublicPost) error {
	if len(posts) == 0 {
		return nil
	}
	targets := make([][]any, 0, len(posts))
	byID := make(map[string]*PublicPost, len(posts))
	for i := range posts {
		post := &posts[i]
		targets = append(targets, []any{post.ID, post.ContentVersion})
		byID[post.ID] = post
	}
	var refs []entity.WhisperVersionImage
	err := db.WithContext(ctx).Table("public.whisper_version_images AS r").
		Select("r.post_id", "r.content_version", "r.image_id", "r.position").
		Joins("JOIN public.whisper_images AS i ON i.id=r.image_id").
		Where("(r.post_id,r.content_version) IN ?", targets).
		Where("i.scan_state='approved' AND i.installed_at IS NOT NULL AND i.cleanup_started_at IS NULL AND i.removed_at IS NULL").
		Order("r.post_id, r.position").
		Scan(&refs).Error
	if err != nil {
		return err
	}
	for _, ref := range refs {
		post := byID[ref.PostID]
		image := ownerImage(ref.ImageID, ref.Position, "approved")
		post.Images = append(post.Images, publicImage(ref.PostID, ref.ContentVersion, image))
	}
	return nil
}

func availableImage(db *gorm.DB, id string, row *entity.WhisperImage) error {
	e := db.Where("id=? AND installed_at IS NOT NULL AND scan_state='approved' AND removed_at IS NULL AND cleanup_started_at IS NULL", id).Take(row).Error
	return missingRow(e)
}

// ReadImage 公开读取严格固定当前已发布版本，本人读取不得绕过已绑定帖子的屏障。
func (s *Service) ReadImage(ctx context.Context, token, rid, imageID, postID string, version int64, variant string) (out []byte, err error) {
	defer s.completed("image_read", rid, time.Now(), &err)
	readRow, err := s.authorizeStoredImage(ctx, token, imageID, postID, version, false)
	if err != nil {
		return nil, err
	}
	out, err = s.readImageBytes(ctx, readRow, variant)
	if err != nil {
		return nil, err
	}
	row, err := s.authorizeStoredImage(ctx, token, imageID, postID, version, false)
	if err != nil {
		clear(out)
		return nil, err
	}
	if row.ObjectKey != readRow.ObjectKey || row.ObjectVersion != readRow.ObjectVersion ||
		row.ThumbnailVersion != readRow.ThumbnailVersion || row.PreviewVersion != readRow.PreviewVersion {
		clear(out)
		return nil, command.ErrNotFound
	}
	return out, nil
}

func (s *Service) authorizeStoredImage(ctx context.Context, token, imageID, postID string, version int64, statusOnly bool) (entity.WhisperImage, error) {
	var row entity.WhisperImage
	if !s.config.Enabled {
		return row, ErrModuleUnavailable
	}
	var cat CatalogSnapshot
	if postID != "" {
		// 目录使用同一连接池，需先读取再开启授权事务。
		bounded, cancel := context.WithTimeout(ctx, s.config.Command.Timeout)
		var e error
		cat, e = s.resources(bounded)
		cancel()
		if e != nil {
			return row, e
		}
	}
	err := s.transaction(ctx, func(db *gorm.DB, now time.Time) error {
		a, e := reader(ctx, db, token, now, postID != "")
		if e != nil {
			return e
		}
		if postID == "" {
			query := db.Where("id=? AND installed_at IS NOT NULL AND removed_at IS NULL AND cleanup_started_at IS NULL", imageID)
			if !statusOnly {
				query = query.Where("scan_state IN ('pending','approved')")
			}
			e = missingRow(query.Take(&row).Error)
		} else {
			e = availableImage(db, imageID, &row)
		}
		if e != nil {
			return e
		}
		if postID != "" {
			p, e := s.publicPostBase(ctx, db, now, postID, a, cat)
			if e != nil {
				return e
			}
			if p.ContentVersion != version {
				return command.ErrNotFound
			}
			var match int64
			if e = db.Model(&entity.WhisperVersionImage{}).Where("post_id=? AND content_version=? AND image_id=?", postID, version, imageID).Count(&match).Error; e != nil {
				return e
			}
			if match != 1 {
				return command.ErrNotFound
			}
			return nil
		}
		if row.OwnerID == nil || *row.OwnerID != a.ID {
			return command.ErrNotFound
		}
		var refs []entity.WhisperVersionImage
		if e = db.Where("image_id=?", imageID).Order("content_version DESC").Limit(1).Find(&refs).Error; e != nil {
			return e
		}
		if len(refs) == 0 {
			return nil
		}
		p, e := loadPost(ctx, db, refs[0].PostID)
		if e != nil {
			return e
		}
		if refs[0].ContentVersion != p.post.CurrentContentVersion || slices.Contains([]string{"privacy_hold", "isolated", "restricted", "withdrawn"}, postState(p)) {
			return command.ErrNotFound
		}
		return nil
	})
	return row, err
}

// ImageReviewStatus 复用作者图片权限，只返回审核结果，不读取对象。
func (s *Service) ImageReviewStatus(ctx context.Context, token, rid, id string) (_ string, err error) {
	defer s.completed("image_review_status", rid, time.Now(), &err)
	if !ValidID(id) {
		return "", command.ErrInvalid
	}
	row, err := s.authorizeStoredImage(ctx, token, id, "", 0, true)
	if err != nil {
		return "", err
	}
	if row.ScanState == "pending" && row.InstalledAt != nil && !time.Now().Before(row.InstalledAt.Add(35*time.Minute)) {
		return "rejected", nil
	}
	return row.ScanState, nil
}

// PreviewImageRevision 复用读图授权，返回当前预览对象摘要。
func (s *Service) PreviewImageRevision(ctx context.Context, token, rid, imageID, postID string, version int64) (_ string, err error) {
	defer s.completed("image_preview_revision", rid, time.Now(), &err)
	row, err := s.authorizeStoredImage(ctx, token, imageID, postID, version, false)
	if err != nil {
		return "", err
	}
	if row.ObjectKey != imageinput.ContentObjectKey("whisper", row.ID) || row.PreviewVersion == "" {
		return "", command.ErrUnavailable
	}
	return row.PreviewVersion, nil
}

// ReadReviewedImage 供应用装配层在前后分别复核审核案件及图片归属后调用。
func (s *Service) ReadReviewedImage(ctx context.Context, id, variant string) ([]byte, error) {
	var row entity.WhisperImage
	if err := availableImage(s.db.WithContext(ctx), id, &row); err != nil {
		return nil, err
	}
	return s.readImageBytes(ctx, row, variant)
}

func (s *Service) readImageBytes(ctx context.Context, row entity.WhisperImage, variant string) ([]byte, error) {
	if s.imageObjects == nil || row.ObjectKey != imageinput.ContentObjectKey("whisper", row.ID) {
		return nil, command.ErrUnavailable
	}
	version := row.ObjectVersion
	switch variant {
	case "thumbnail":
		version = row.ThumbnailVersion
	case "preview":
		version = row.PreviewVersion
	case "":
	default:
		return nil, command.ErrInvalid
	}
	if version == "" {
		return nil, command.ErrUnavailable
	}
	select {
	case s.imageSlots <- struct{}{}:
		defer func() { <-s.imageSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	reader, err := s.imageObjects.Open(ctx, imageinput.ContentVariantKey(row.ObjectKey, variant), version)
	if err != nil {
		return nil, command.ErrUnavailable
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, ImageMaxBytes+1))
	if err != nil || len(data) == 0 || len(data) > ImageMaxBytes ||
		variant == "" && int64(len(data)) != row.ByteSize {
		clear(data)
		return nil, command.ErrUnavailable
	}
	return data, nil
}
