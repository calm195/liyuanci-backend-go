package wish

import (
	"context"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/publishingpolicy"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// ImageMaxBytes 限制原始输入及去除元数据后的图片大小。
const ImageMaxBytes = 4 << 20

// ImageObjects 提供不可变的私有图片写入与完整性读取。
type ImageObjects interface {
	PutOnce(context.Context, string, []byte) (string, error)
	Open(context.Context, string, string) (io.ReadCloser, error)
}

// ImageScanner 对规范化图片执行安全审核，故障与拒绝分别处理。
type ImageScanner interface {
	Scan(context.Context, []byte, string) (bool, error)
}

// AvatarReader 只为已经允许公开的头像生成短效地址。
type AvatarReader interface {
	AvatarURL(context.Context, string) (string, error)
}

// Image 是客户端可读取的图片引用，不包含私有对象键。
type Image struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	Position  int16  `json:"position"`
	ScanState string `json:"scan_state"`
}

// SetImages 由应用装配图片依赖，不执行外部调用。
func (s *Service) SetImages(objects ImageObjects, scanner ImageScanner, avatars AvatarReader) {
	s.imageObjects = objects
	s.imageScanner = scanner
	s.avatarReader = avatars
}

// ImagesEnabled 表示图片上传所需的存储和检测依赖均已装配。
func (s *Service) ImagesEnabled() bool {
	return s.imageObjects != nil && s.imageScanner != nil
}

// SetImageBudget 在应用监听前注入与悄悄话共享的图像处理预算。
func (s *Service) SetImageBudget(budget *imageinput.ContentImageBudget) {
	s.imageBudget = budget
}

func imageCommand(kind string) command.Definition {
	return command.Definition{Kind: kind, Method: "POST", ResourcePath: "/api/v1/wish-images/" + kind, ActorKind: "student", Access: command.Ordinary, RetainReceipt: true,
		Discover: func(context.Context, *gorm.DB, command.Subject) (command.Discovery, error) {
			return command.Discovery{}, nil
		},
		Authorize: func(context.Context, *command.Tx) error { return nil },
	}
}

// UploadImage 先持久预约、同步安全扫描并写入对象，再返回图片引用及异步审核状态。
// 响应丢失后相同键与相同规范化图片复用原资源，任何阶段失败均保留可清理引用。
func (s *Service) UploadImage(ctx context.Context, token, key, rid, media string, source io.Reader) (out Image, err error) {
	start := time.Now()
	var timings imageinput.ContentImageTimings
	defer func() {
		s.policy.finish("心愿图片上传完成", "wish.image.upload", rid, start, err, timings.Fields()...)
	}()
	if !validCommandKey(key) {
		return out, command.ErrInvalid
	}
	if !s.ImagesEnabled() {
		return out, command.ErrUnavailable
	}
	var actor string
	err = s.readTransaction(ctx, func(db *gorm.DB, now time.Time) error {
		var e error
		actor, e = currentReader(ctx, db, token, now)
		if e != nil {
			return e
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	select {
	case s.imageSlots <- struct{}{}:
		defer func() { <-s.imageSlots }()
	default:
		return out, command.ErrUnavailable
	}
	upload, err := s.imageBudget.Normalize(ctx, source, media, ImageMaxBytes, &timings)
	if err != nil {
		return out, err
	}
	defer upload.Clear()
	input := command.Input{Token: token, IdempotencyKey: key, RequestID: rid, Request: upload.Digest()}
	var row entity.WishImage
	definition := imageCommand("wish.image.reserve")
	definition.PreserveStudentVerificationOnReplay = true
	definition.Apply = func(ctx context.Context, tx *command.Tx) (string, error) {
		if _, e := publishingpolicy.AdmitStudent(ctx, tx, publishingpolicy.Wish); e != nil {
			return "", e
		}
		id := uuid.NewString()
		owner := tx.Actor().ID
		row = entity.WishImage{
			ID: id, OwnerID: &owner, ObjectKey: imageinput.ContentObjectKey("wish", id),
			ByteSize: int64(len(upload.Data)), Width: upload.Width, Height: upload.Height,
			ScanState: "pending", RemovableAfter: tx.Now().Add(24 * time.Hour),
		}
		return id, tx.DB().WithContext(ctx).Create(&row).Error
	}
	definition.Resolve = func(ctx context.Context, tx *command.Tx, id string) error {
		if e := tx.DB().WithContext(ctx).Where("id=? AND owner_id=?", id, tx.Actor().ID).Take(&row).Error; e != nil {
			return command.ErrNotFound
		}
		if row.ScanState == "rejected" && row.InstalledAt == nil {
			return command.ErrContentViolation
		}
		if row.RemovedAt != nil || row.CleanupStartedAt != nil {
			return command.ErrConflict
		}
		// 切换前的预约和历史对象只由离线工具处理，在线写入仅接受新对象键。
		if row.ObjectKey != imageinput.ContentObjectKey("wish", id) {
			return command.ErrConflict
		}
		if row.InstalledAt != nil {
			return nil
		}
		if row.UploadUntil != nil && row.UploadUntil.After(tx.Now()) {
			return command.ErrConflict
		}
		until := tx.Now().Add(90 * time.Second)
		changed := tx.DB().Model(&entity.WishImage{}).
			Where(
				"id=? AND object_key=? AND scan_state<>'rejected' AND installed_at IS NULL AND cleanup_started_at IS NULL AND removed_at IS NULL AND (upload_until IS NULL OR upload_until<=?)",
				id, row.ObjectKey, tx.Now(),
			).
			Update("upload_until", until)
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return command.ErrConflict
		}
		row.UploadUntil = &until
		return nil
	}
	if _, err = s.engine.Execute(ctx, definition, input); errors.Is(err, command.ErrIdempotencyConflict) {
		matched, e := s.imageBudget.LegacyPNG(ctx, &upload, ImageMaxBytes, &timings)
		if e != nil {
			return out, e
		}
		if matched {
			// 仅复用旧版回执。如果回执已过期，禁止用旧编码创建新预约。
			input.Request = upload.Digest()
			definition.Apply = func(context.Context, *command.Tx) (string, error) { return "", command.ErrIdempotencyConflict }
			_, err = s.engine.Execute(ctx, definition, input)
		}
	}
	upload.ForgetLegacy()
	if err != nil {
		return out, err
	}
	if row.InstalledAt != nil {
		return s.checkInstalledImage(ctx, actor, row.ID, wishImageScanState(row, time.Now()), upload.Data, &timings)
	}
	defer func() {
		bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.config.Command.Timeout)
		defer cancel()
		_ = s.db.WithContext(bounded).Model(&entity.WishImage{}).Where("id=? AND upload_until=?", row.ID, *row.UploadUntil).Update("upload_until", nil).Error
	}()
	bounded, cancel := context.WithDeadline(ctx, *row.UploadUntil)
	defer cancel()
	stage := time.Now()
	approved, e := s.imageScanner.Scan(bounded, upload.Data, upload.Media)
	timings.Safety = time.Since(stage)
	if e != nil {
		return out, command.ErrUnavailable
	}
	if !approved {
		_ = s.db.WithContext(bounded).Model(&entity.WishImage{}).Where("id=? AND upload_until=?", row.ID, *row.UploadUntil).Updates(map[string]any{"scan_state": "rejected", "removable_after": time.Now().UTC()}).Error
		return out, command.ErrContentViolation
	}
	stored, e := s.imageBudget.StoreContentImage(bounded, s.imageObjects, row.ObjectKey, upload.Data, &timings)
	if e != nil {
		return out, command.ErrUnavailable
	}
	state := "approved"
	if s.publicImage != nil {
		state = "pending"
	}
	install := imageCommand("wish.image.install")
	install.Apply = func(ctx context.Context, tx *command.Tx) (string, error) {
		changed := tx.DB().WithContext(ctx).Model(&entity.WishImage{}).
			Where(
				"id=? AND owner_id=? AND object_key=? AND upload_until=? AND upload_until>? AND cleanup_started_at IS NULL AND removed_at IS NULL",
				row.ID, tx.Actor().ID, row.ObjectKey, *row.UploadUntil, tx.Now(),
			).
			Updates(map[string]any{
				"object_version":    stored.Original,
				"thumbnail_version": stored.Thumbnail,
				"preview_version":   stored.Preview,
				"scan_state":        state,
				"installed_at":      tx.Now(),
				"upload_until":      nil,
			})
		if changed.Error != nil {
			return "", changed.Error
		}
		if changed.RowsAffected != 1 {
			return "", command.ErrConflict
		}
		return row.ID, nil
	}
	install.Resolve = func(ctx context.Context, tx *command.Tx, id string) error {
		var current entity.WishImage
		if e := tx.DB().WithContext(ctx).Where("id=? AND owner_id=? AND installed_at IS NOT NULL AND removed_at IS NULL AND cleanup_started_at IS NULL", id, tx.Actor().ID).Take(&current).Error; e != nil {
			return command.ErrNotFound
		}
		out = imageProjection(id, "", 0, current.ScanState)
		return nil
	}
	if _, err = s.engine.Execute(bounded, install, input); err != nil {
		return Image{}, err
	}
	return s.checkInstalledImage(bounded, actor, out.ID, out.ScanState, upload.Data, &timings)
}

const wishImageReviewWindow = 35 * time.Minute

func wishImageScanState(row entity.WishImage, now time.Time) string {
	if row.ScanState == "pending" && row.InstalledAt != nil && !now.Before(row.InstalledAt.Add(wishImageReviewWindow)) {
		return "rejected"
	}
	return row.ScanState
}

func (s *Service) checkInstalledImage(ctx context.Context, owner, id, state string, data []byte, timings *imageinput.ContentImageTimings) (Image, error) {
	if state != "pending" || s.publicImage == nil {
		return imageProjection(id, "", 0, state), nil
	}
	start := time.Now()
	err := s.publicImage(ctx, owner, id, 3, data)
	timings.WeChat = time.Since(start)
	switch {
	case err == nil:
		state = "approved"
	case errors.Is(err, command.ErrContentViolation), errors.Is(err, command.ErrContentReview):
		state = "rejected"
	case errors.Is(err, command.ErrMediaReviewPending):
		return imageProjection(id, "", 0, state), nil
	default:
		return Image{}, err
	}
	if err = RecordImageReview(ctx, s.db, owner, id, state); err != nil {
		return Image{}, err
	}
	return imageProjection(id, "", 0, state), nil
}

// RecordImageReview 仅允许当前有效的上传者和图片落下首个审核终态。
func RecordImageReview(ctx context.Context, db *gorm.DB, owner, id, state string) error {
	if !validWishID(owner) || !validWishID(id) || state != "approved" && state != "rejected" {
		return command.ErrInvalid
	}
	return db.WithContext(ctx).Model(&entity.WishImage{}).
		Where("id=? AND owner_id=? AND scan_state='pending' AND installed_at>statement_timestamp()-? * interval '1 second' AND removed_at IS NULL AND cleanup_started_at IS NULL AND EXISTS (SELECT 1 FROM public.accounts a WHERE a.id=owner_id AND a.lifecycle='active')",
			id, owner, int(wishImageReviewWindow.Seconds())).
		Update("scan_state", state).Error
}

func imageProjection(id, wishID string, position int16, state string) Image {
	url := "/api/v1/wish-images/" + id
	if wishID != "" {
		url += "?wish_id=" + wishID
	}
	return Image{ID: id, URL: url, Position: position, ScanState: state}
}

func bindWishImages(ctx context.Context, db *gorm.DB, id string, version int64, owner string, images []string) error {
	if len(images) > 3 {
		return command.ErrInvalid
	}
	ordered := slices.Clone(images)
	slices.Sort(ordered)
	var rows []entity.WishImage
	if len(ordered) > 0 {
		if e := db.WithContext(ctx).Where("id IN ? AND owner_id=? AND installed_at IS NOT NULL AND cleanup_started_at IS NULL AND removed_at IS NULL", ordered, owner).Order("id").Clauses(clause.Locking{Strength: "UPDATE"}).Find(&rows).Error; e != nil {
			return e
		}
		if len(rows) != len(images) {
			return command.ErrInvalid
		}
		blocked, e := imageReferencesBlocked(ctx, db, ordered)
		if e != nil {
			return e
		}
		if blocked {
			return command.ErrInvalid
		}
	}
	for position, image := range images {
		if e := db.WithContext(ctx).Create(&entity.WishVersionImage{WishID: id, ContentVersion: version, ImageID: image, Position: int16(position)}).Error; e != nil {
			return e
		}
	}
	return nil
}

func validateBoundImages(ctx context.Context, db *gorm.DB, id string, version int64) error {
	state, err := ReviewImageState(ctx, db, id, version)
	if err == nil && state != "approved" {
		err = command.ErrConflict
	}
	return err
}

// ReviewImageState 聚合精确心愿版本的配图状态，公示前必须全部通过。
func ReviewImageState(ctx context.Context, db *gorm.DB, id string, version int64) (string, error) {
	var state string
	err := db.WithContext(ctx).Raw(`SELECT CASE
		WHEN bool_or(i.scan_state='rejected') THEN 'rejected'
		WHEN bool_or(i.id IS NULL OR i.installed_at IS NULL OR i.cleanup_started_at IS NOT NULL OR i.removed_at IS NOT NULL
			OR (i.scan_state='pending' AND i.installed_at<=statement_timestamp()-? * interval '1 second')) THEN 'expired'
		WHEN bool_or(i.scan_state='pending') THEN 'pending'
		ELSE 'approved' END
		FROM public.wish_version_images r LEFT JOIN public.wish_images i ON i.id=r.image_id
		WHERE r.wish_id=? AND r.content_version=?`, int(wishImageReviewWindow.Seconds()), id, version).Scan(&state).Error
	return state, err
}

// ReadVersionImages 返回精确内容版本的安全图片引用，调用者须先复核该版本读取资格。
func ReadVersionImages(ctx context.Context, db *gorm.DB, id string, version int64) ([]Image, error) {
	all, err := pageImages(ctx, db, [][]any{{id, version}})
	if err != nil {
		return nil, err
	}
	return append([]Image{}, all[versionKey{id, version}]...), nil
}

func pageImages(ctx context.Context, db *gorm.DB, versions [][]any) (map[versionKey][]Image, error) {
	var refs []struct {
		WishID         string
		ContentVersion int64
		ImageID        string
		Position       int16
		ScanState      string
	}
	if e := db.WithContext(ctx).Table("public.wish_version_images r").
		Select("r.wish_id,r.content_version,r.image_id,r.position,CASE WHEN i.removed_at IS NOT NULL OR i.cleanup_started_at IS NOT NULL OR i.installed_at IS NULL OR (i.scan_state='pending' AND i.installed_at<=statement_timestamp()-? * interval '1 second') THEN 'rejected' ELSE i.scan_state END AS scan_state", int(wishImageReviewWindow.Seconds())).
		Joins("JOIN public.wish_images i ON i.id=r.image_id").
		Where("(r.wish_id,r.content_version) IN ?", versions).Order("r.position").Scan(&refs).Error; e != nil {
		return nil, e
	}
	out := make(map[versionKey][]Image)
	for _, ref := range refs {
		k := versionKey{ref.WishID, ref.ContentVersion}
		out[k] = append(out[k], imageProjection(ref.ImageID, ref.WishID, ref.Position, ref.ScanState))
	}
	return out, nil
}

func (s *Service) authorizeImage(ctx context.Context, token, id, wishID string, statusOnly bool) (row entity.WishImage, err error) {
	err = s.readTransaction(ctx, func(db *gorm.DB, now time.Time) error {
		actor := ""
		var e error
		if token != "" {
			actor, e = currentReader(ctx, db, token, now)
			if e != nil {
				return e
			}
		}
		if e = db.Where("id=? AND installed_at IS NOT NULL AND removed_at IS NULL AND cleanup_started_at IS NULL", id).Take(&row).Error; e != nil {
			if errors.Is(e, gorm.ErrRecordNotFound) {
				return command.ErrNotFound
			}
			return e
		}
		if wishID == "" {
			if row.OwnerID == nil || *row.OwnerID != actor || !statusOnly && wishImageScanState(row, now) == "rejected" {
				return command.ErrNotFound
			}
			return authorizeImagePreview(ctx, db, id)
		}
		if row.ScanState != "approved" {
			return command.ErrNotFound
		}
		a, e := readAggregate(ctx, db, wishID, false)
		if e != nil {
			return e
		}
		var bound int64
		if e = db.Model(&entity.WishVersionImage{}).Where("wish_id=? AND content_version=? AND image_id=?", wishID, a.row.CurrentContentVersion, id).Count(&bound).Error; e != nil {
			return e
		}
		if bound != 1 || a.row.OperationalHidden || a.event != nil && !TaskBoxSupported(ctx) {
			return command.ErrNotFound
		}
		if a.snapshot.PrivacyHeld || a.snapshot.Restricted || !a.owner.Active {
			return command.ErrNotFound
		}
		blocked, e := imageReferencesBlocked(ctx, db, []string{id})
		if e != nil {
			return e
		}
		if blocked {
			return command.ErrNotFound
		}
		if actor == a.row.OwnerID {
			return nil
		}
		if _, e = s.publicContent(ctx, "", now, a); e == nil {
			return nil
		}
		if actor != "" && slices.Contains([]State{Matching, Realized, Fulfilled}, a.snapshot.State) && reviewReady(a.snapshot) {
			var matched int64
			if e = db.Model(&entity.Match{}).Where("wish_id=? AND helper_id=? AND status='current'", wishID, actor).Count(&matched).Error; e != nil {
				return e
			}
			if matched == 1 {
				return nil
			}
		}
		return command.ErrNotFound
	})
	return
}

// authorizeImagePreview 不让上传时的无来源URL绕过后来的删除、换图或治理屏障。
// 尚未绑定的上传可供作者预览；一旦绑定，只允许仍属于当前未删除正文的图片。
func authorizeImagePreview(ctx context.Context, db *gorm.DB, id string) error {
	var scope struct {
		Referenced, Current int64
	}
	err := db.WithContext(ctx).Raw(`SELECT
 (SELECT count(*) FROM public.wish_version_images WHERE image_id=?) AS referenced,
 (SELECT count(*) FROM public.wish_version_images r JOIN public.wishes w ON w.id=r.wish_id
  WHERE r.image_id=? AND r.content_version IN (w.current_content_version,w.revision_content_version) AND w.draft_deleted_at IS NULL
    AND (w.task_box_event_id IS NULL OR ?)) AS current`, id, id, TaskBoxSupported(ctx)).Scan(&scope).Error
	if err != nil {
		return err
	}
	blocked, err := imageReferencesBlocked(ctx, db, []string{id})
	if err != nil {
		return err
	}
	if blocked || scope.Referenced > 0 && scope.Current == 0 {
		return command.ErrNotFound
	}
	return nil
}

// imageReferencesBlocked 检查全部引用来源，不能通过复制到另一个心愿绕过原来源屏障。
func imageReferencesBlocked(ctx context.Context, db *gorm.DB, images []string) (bool, error) {
	var blocked int64
	err := db.WithContext(ctx).Raw(`SELECT
 (SELECT count(*) FROM public.privacy_holds h WHERE h.target_kind='wish' AND h.status='active'
  AND h.target_id IN(SELECT wish_id FROM public.wish_version_images WHERE image_id IN ?))+
 (SELECT count(*) FROM public.content_restrictions x JOIN public.content_registry c ON c.id=x.content_id
  WHERE x.active AND c.kind='wish' AND c.entity_id IN(SELECT wish_id FROM public.wish_version_images WHERE image_id IN ?))`, images, images).Scan(&blocked).Error
	return blocked > 0, err
}

// ReadImage 在外部读取前后复核权限，撤下或屏障不能通过旧URL继续读取。
func (s *Service) ReadImage(ctx context.Context, token, rid, id, wishID string) (data []byte, err error) {
	return s.ReadImageVariant(ctx, token, rid, id, wishID, "")
}

// ReadImageVariant 的展示图和原图共享完整权限边界，缓存不能绕过下架、换图或治理。
func (s *Service) ReadImageVariant(ctx context.Context, token, rid, id, wishID, variant string) (data []byte, err error) {
	defer s.queryDone("wish.image.read", rid, time.Now(), &err)
	if !validWishID(id) || wishID != "" && !validWishID(wishID) || !validImageVariant(variant) {
		return nil, command.ErrInvalid
	}
	row, err := s.authorizeImage(ctx, token, id, wishID, false)
	if err != nil {
		return nil, err
	}
	data, err = s.readImageVariant(ctx, row, variant)
	if err != nil {
		return nil, err
	}
	current, err := s.authorizeImage(ctx, token, id, wishID, false)
	if err != nil {
		clear(data)
		return nil, err
	}
	if current.ObjectKey != row.ObjectKey || current.ObjectVersion != row.ObjectVersion ||
		current.ThumbnailVersion != row.ThumbnailVersion || current.PreviewVersion != row.PreviewVersion {
		clear(data)
		return nil, command.ErrNotFound
	}
	return
}

// PreviewImageRevision 复用读图授权，返回当前预览对象摘要。
func (s *Service) PreviewImageRevision(ctx context.Context, token, rid, id, wishID string) (_ string, err error) {
	defer s.queryDone("wish.image.preview_revision", rid, time.Now(), &err)
	if !validWishID(id) || wishID != "" && !validWishID(wishID) {
		return "", command.ErrInvalid
	}
	row, err := s.authorizeImage(ctx, token, id, wishID, false)
	if err != nil {
		return "", err
	}
	if row.ObjectKey != imageinput.ContentObjectKey("wish", row.ID) || row.PreviewVersion == "" {
		return "", command.ErrUnavailable
	}
	return row.PreviewVersion, nil
}

// ImageReviewStatus 只向图片当前上传者交付审核状态，不读取 COS。
func (s *Service) ImageReviewStatus(ctx context.Context, token, rid, id string) (_ string, err error) {
	defer s.queryDone("wish.image.review_status", rid, time.Now(), &err)
	if !validWishID(id) {
		return "", command.ErrInvalid
	}
	row, err := s.authorizeImage(ctx, token, id, "", true)
	if err != nil {
		return "", err
	}
	return wishImageScanState(row, time.Now()), nil
}

// ReadReviewedImage 仅供已经复核案件和精确图片归属的后台装配入口读取，不注册为无授权路由。
func (s *Service) ReadReviewedImage(ctx context.Context, id string) ([]byte, error) {
	return s.ReadReviewedImageVariant(ctx, id, "")
}

// ReadReviewedImageVariant 由后台装配层在读取前后复核当前案件权限。
func (s *Service) ReadReviewedImageVariant(ctx context.Context, id, variant string) ([]byte, error) {
	if !validImageVariant(variant) {
		return nil, command.ErrInvalid
	}
	var row entity.WishImage
	if e := s.db.WithContext(ctx).Where("id=? AND installed_at IS NOT NULL AND removed_at IS NULL AND cleanup_started_at IS NULL", id).Take(&row).Error; e != nil {
		return nil, command.ErrNotFound
	}
	return s.readImageVariant(ctx, row, variant)
}
