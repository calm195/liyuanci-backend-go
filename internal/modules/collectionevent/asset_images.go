package collectionevent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
)

// AssetMaxBytes 复用社区图文的原图与规范化大小限制。
const AssetMaxBytes = imageinput.BannerAssetMaxBytes

// Image 返回验证后的图片字节及实际媒体类型。
type Image struct {
	Data []byte
	MIME string
}

type uploadDigest struct {
	AssetRename
	Digest string `json:"digest"`
	MIME   string `json:"mime"`
}

// AuthorizeBannerUpload 拒绝无轮播权限的请求在 HTTP 层读取和验证上传内容。
func (s *Service) AuthorizeBannerUpload(ctx context.Context, token string) error {
	return s.admin(ctx, token, adminauth.ManageHomeBanners, func(*gorm.DB, command.Actor) error { return nil })
}

// ValidAssetUploadTitle 统一校验普通上传与直传预约使用的素材名称。
func ValidAssetUploadTitle(title string) bool {
	return boundedText(strings.TrimSpace(title), 120)
}

// UploadAsset 扫描并保存新素材或新版本。现有发布始终保持原图片版本。
func (s *Service) UploadAsset(ctx context.Context, token, key, rid, id, mime string, raw []byte, in AssetRename) (_ LibraryAsset, err error) {
	started := time.Now()
	defer func() {
		if s.logger == nil {
			return
		}
		s.logger.Info("轮播图片上传已处理", zap.String("request_id", rid),
			zap.Bool("succeeded", err == nil), zap.Duration("elapsed", time.Since(started)))
	}()
	in.Title = strings.TrimSpace(in.Title)
	switch {
	case id == "" && in.ExpectedVersion == 0 && ValidAssetUploadTitle(in.Title):
	case validID(id) && in.ExpectedVersion > 0 && in.Title == "":
	default:
		return LibraryAsset{}, command.ErrInvalid
	}
	if err = s.AuthorizeBannerUpload(ctx, token); err != nil {
		return LibraryAsset{}, err
	}
	digest := sha256.Sum256(raw)
	input := uploadDigest{AssetRename: in, Digest: hex.EncodeToString(digest[:]), MIME: mime}
	path, kind, version := "/admin/home/banner-assets", "collection.asset.create", int64(1)
	if id != "" {
		path, kind, version = path+"/"+id+"/versions", "collection.asset.replace", in.ExpectedVersion+1
	}
	var accepted LibraryAsset
	// 先检查已提交回执。核实无需重新解码、扫描或占用上传槽。
	err = s.adminCommand(ctx, token, key, rid, http.MethodPost, path, kind, adminauth.ManageHomeBanners, input,
		func(*command.Tx) (string, error) {
			if id == originalHeroAssetID {
				return "", adminauth.ErrConflict
			}
			return "", command.ErrPreparationRequired
		},
		func(tx *command.Tx, ref string) (e error) {
			accepted, e = resolveAssetUpload(tx, ref, version)
			return
		})
	if !errors.Is(err, command.ErrPreparationRequired) {
		return accepted, err
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return LibraryAsset{}, adminauth.ErrRateLimited
	}
	img, err := imageinput.NormalizeContentUpload(bytes.NewReader(raw), mime, AssetMaxBytes)
	if err != nil {
		return LibraryAsset{}, err
	}
	defer img.Clear()
	// 外部扫描在数据库事务前进行。已提交的同键回执可核实，即使本次扫描失败。
	scanErr := s.scanAssetImage(ctx, img.Data, img.Media)
	if id == "" {
		return s.createAsset(ctx, token, key, rid, input, img, scanErr)
	}
	return s.modifyAsset(ctx, token, key, rid, id, "POST", "replace", input, in.ExpectedVersion,
		func(tx *command.Tx, row *entity.CommunityBannerAsset) error {
			if scanErr != nil {
				return scanErr
			}
			imageID, err := s.storeAssetImage(tx, key, path, input, row.ID, img)
			if err == nil {
				row.CurrentImageID = imageID
			}
			return err
		})
}

func (s *Service) scanAssetImage(ctx context.Context, data []byte, mime string) error {
	if s.scanner == nil || s.objects == nil {
		return command.ErrUnavailable
	}
	scanContext, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	passed, err := s.scanner.Scan(scanContext, data, mime)
	if errors.Is(err, command.ErrInvalid) || (err == nil && !passed) {
		return command.ErrContentViolation
	}
	if err != nil {
		return command.ErrUnavailable
	}
	return nil
}

func (s *Service) createAsset(ctx context.Context, token, key, rid string, input uploadDigest,
	img imageinput.ContentUpload, scanErr error) (out LibraryAsset, err error) {
	const path = "/admin/home/banner-assets"
	err = s.adminCommand(ctx, token, key, rid, "POST", path, "collection.asset.create", adminauth.ManageHomeBanners, input,
		func(tx *command.Tx) (string, error) {
			if scanErr != nil {
				return "", scanErr
			}
			imageID, err := assetImageCommandID(tx.Actor().ID, key, path, input, img.Digest())
			if err != nil {
				return "", err
			}
			row := entity.CommunityBannerAsset{
				ID: uuid.NewString(), Title: input.Title, CurrentImageID: imageID, Version: 1, CreatedAt: tx.Now(),
			}
			if err = tx.DB().Create(&row).Error; err != nil {
				return "", err
			}
			if _, err = s.storeAssetImage(tx, key, path, input, row.ID, img); err != nil {
				return "", err
			}
			if err = tx.SetResultVersion(row.CurrentImageID, row.Version); err != nil {
				return "", err
			}
			return row.ID, configurationAudit(tx, "asset", row.ID, nil, row)
		}, func(tx *command.Tx, id string) (e error) {
			out, e = resolveAssetUpload(tx, id, 1)
			return
		})
	return
}

// 优先使用回执直接记录的原图。只有历史回执才依赖唯一的审计记录。
func resolveAssetUpload(tx *command.Tx, id string, version int64) (LibraryAsset, error) {
	db := tx.DB()
	row, err := assetRow(db, id, true)
	if errors.Is(err, command.ErrNotFound) || (err == nil && row.Deleted) {
		return LibraryAsset{}, command.ErrBannerUploadAssetRemoved
	}
	if err != nil {
		return LibraryAsset{}, err
	}
	imageID, acceptedVersion, versioned := tx.ResultVersion()
	if versioned {
		if !validID(imageID) || acceptedVersion != version {
			return LibraryAsset{}, command.ErrBannerUploadRecheckRequired
		}
		var image entity.CommunityBannerAssetImage
		err = db.Where("id=? AND asset_id=?", imageID, id).Take(&image).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return LibraryAsset{}, command.ErrBannerUploadRecheckRequired
		}
	} else {
		imageID, err = legacyUploadImage(tx, id, version)
	}
	if err != nil {
		return LibraryAsset{}, err
	}
	if row.Version < version {
		return LibraryAsset{}, command.ErrBannerUploadRecheckRequired
	}
	if row.Version != version || row.CurrentImageID != imageID {
		return LibraryAsset{}, command.ErrBannerUploadAssetChanged
	}
	refs, err := assetReferenceCount(db, id)
	return libraryProjection(row, refs), err
}

func legacyUploadImage(tx *command.Tx, id string, version int64) (string, error) {
	const imageColumn = `a.after->>'CurrentImageID'`
	records := tx.DB().Table("public.collection_configuration_actions AS a").
		Joins("JOIN public.community_banner_asset_images AS i ON i.id::text="+imageColumn+" AND i.asset_id=a.target_id AND i.created_at=a.changed_at").
		Where("a.target_kind='asset' AND a.target_id=? AND a.admin_id=? AND a.after->>'Version' = ?", id, tx.Actor().ID, strconv.FormatInt(version, 10))
	if version == 1 {
		records = records.Where("a.before IS NULL OR a.before='null'::jsonb")
	} else {
		records = records.Where("a.before->>'Version' = ? AND a.before->>'CurrentImageID' <> "+imageColumn, strconv.FormatInt(version-1, 10))
	}
	var images []string
	err := records.Limit(2).Pluck(imageColumn, &images).Error
	if err != nil {
		return "", err
	}
	if len(images) != 1 {
		return "", command.ErrBannerUploadRecheckRequired
	}
	return images[0], nil
}

func assetImageCommandID(actor, key, path string, in uploadDigest, digest string) (string, error) {
	material, err := json.Marshal([]any{"banner-asset-image", actor, path, key, in, digest})
	if err != nil {
		return "", err
	}
	defer clear(material)
	return uuid.NewSHA1(uuid.NameSpaceOID, material).String(), nil
}

func (s *Service) storeAssetImage(tx *command.Tx, key, path string, in uploadDigest, assetID string, img imageinput.ContentUpload) (string, error) {
	digest := img.Digest()
	id, err := assetImageCommandID(tx.Actor().ID, key, path, in, digest)
	if err != nil {
		return "", err
	}
	// 写入对象键由本条命令与规范化字节决定，事务失败后原请求复用对象。
	object := "banner-asset-images/" + id
	version, err := s.objects.PutOnce(tx.DB().Statement.Context, object, img.Data)
	if err != nil || strings.TrimPrefix(version, "sha256:") != digest {
		// 本次写对象失败时，同键请求仍可能在其他实例准备提交。
		return "", command.ErrUnavailable
	}
	row := entity.CommunityBannerAssetImage{
		ID: id, AssetID: assetID, ObjectKey: &object, ObjectVersion: &version, MediaType: img.Media, CreatedAt: tx.Now(),
	}
	return id, tx.DB().Create(&row).Error
}

// PublicAssetImage 返回仍可用的预置图片，或当前公开展示的指定上传版本。
func (s *Service) PublicAssetImage(ctx context.Context, id string) (Image, error) {
	db := s.db.WithContext(ctx)
	row, err := bindingImage(db, id, false)
	if err != nil {
		return Image{}, err
	}
	if row.ObjectKey != nil {
		var visible bool
		err = db.Raw(`
			SELECT EXISTS (
				SELECT 1 FROM public.community_home_banners b
				WHERE b.image_asset_id = ? AND b.online AND NOT b.deleted
				  AND (b.kind <> 'event' OR EXISTS (
					SELECT 1 FROM public.collection_events e
					WHERE e.id::text = b.target_value AND e.published))
				UNION ALL
				SELECT 1 FROM public.community_home_heroes h WHERE h.image_asset_id = ?
			)`, id, id).Scan(&visible).Error
		if err != nil {
			return Image{}, err
		}
		if !visible {
			return Image{}, command.ErrNotFound
		}
	}
	image, err := s.readAssetImage(ctx, row)
	if errors.Is(err, command.ErrBannerImageInvalid) {
		return Image{}, command.ErrNotFound
	}
	return image, err
}

// AdminAssetImage 为有轮播配置权限的后台操作者读取指定版本。
func (s *Service) AdminAssetImage(ctx context.Context, token, id string) (Image, error) {
	var row entity.CommunityBannerAssetImage
	err := s.admin(ctx, token, adminauth.ManageHomeBanners, func(db *gorm.DB, _ command.Actor) error {
		var err error
		row, err = bindingImage(db, id, false)
		return err
	})
	if err != nil {
		return Image{}, err
	}
	return s.readAssetImage(ctx, row)
}

func (s *Service) readAssetImage(ctx context.Context, row entity.CommunityBannerAssetImage) (Image, error) {
	if row.ObjectKey == nil && builtinImage(row.ID) {
		extension := ".png"
		if row.ID == originalHeroImageID {
			extension = ".jpg"
		}
		data, err := assetFiles.ReadFile("assets/" + row.ID + extension)
		if err != nil || len(data) == 0 || http.DetectContentType(data) != row.MediaType {
			return Image{}, command.ErrBannerImageInvalid
		}
		return Image{Data: data, MIME: row.MediaType}, nil
	}
	if row.ObjectKey == nil || row.ObjectVersion == nil || *row.ObjectKey != "banner-asset-images/"+row.ID {
		return Image{}, command.ErrBannerImageInvalid
	}
	if s.objects == nil {
		return Image{}, command.ErrBannerImageUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	reader, err := s.objects.Open(ctx, *row.ObjectKey, *row.ObjectVersion)
	if err != nil {
		if errors.Is(err, imageinput.ErrStoredImageInvalid) || errors.Is(err, command.ErrInvalid) || errors.Is(err, command.ErrNotFound) {
			return Image{}, command.ErrBannerImageInvalid
		}
		return Image{}, command.ErrBannerImageUnavailable
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, AssetMaxBytes+1))
	if err != nil {
		clear(data)
		return Image{}, command.ErrBannerImageUnavailable
	}
	digest := sha256.Sum256(data)
	if len(data) > AssetMaxBytes || http.DetectContentType(data) != row.MediaType ||
		strings.TrimPrefix(*row.ObjectVersion, "sha256:") != hex.EncodeToString(digest[:]) {
		clear(data)
		return Image{}, command.ErrBannerImageInvalid
	}
	return Image{Data: data, MIME: row.MediaType}, nil
}

// prepareAsset 检查对象实际字节，在长事务之外执行。
func (s *Service) prepareAsset(ctx context.Context, db *gorm.DB, id string) (entity.CommunityBannerAssetImage, error) {
	row, err := bindingImage(db, id, false)
	if errors.Is(err, command.ErrNotFound) {
		return row, command.ErrBannerImageInvalid
	}
	if err != nil {
		return row, err
	}
	image, err := s.readAssetImage(ctx, row)
	clear(image.Data)
	return row, err
}

func sameImageValue(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func confirmAsset(db *gorm.DB, id string, prepared entity.CommunityBannerAssetImage, preparationError error) error {
	if preparationError != nil {
		return preparationError
	}
	actual, err := bindingImage(db, id, true)
	if errors.Is(err, command.ErrNotFound) {
		return command.ErrBannerImageInvalid
	}
	if err != nil {
		return err
	}
	if actual.AssetID != prepared.AssetID || actual.ID != prepared.ID || actual.MediaType != prepared.MediaType ||
		!sameImageValue(actual.ObjectKey, prepared.ObjectKey) || !sameImageValue(actual.ObjectVersion, prepared.ObjectVersion) {
		return command.ErrBannerImageInvalid
	}
	return nil
}
