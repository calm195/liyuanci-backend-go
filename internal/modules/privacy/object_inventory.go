package privacy

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// AccountObjects 在专用的不可覆盖存储中清理一个私有对象并核实已不存在。
// 无法确认、存储桶开启历史版本或内容与预期摘要不符时均须报错。
type AccountObjects interface {
	EraseAccountObject(ctx context.Context, domain, key, version string) error
}

func (s *Service) itemToken(job string, o objectSpec) string {
	return hex.EncodeToString(s.mac("deletion.object", []string{job, o.Domain, o.AssetID, o.Key, o.Version}))
}

// 归属尚在时按行锁定所有预约，记录待写和仍可能回填的对象。图片规格由统一键规则展开。
func (s *Service) inventory(ctx context.Context, db *gorm.DB, in Intent) (objectManifest, error) {
	inventory := make(objectManifest)
	record := func(o objectSpec) { inventory[s.itemToken(in.ID, o)] = o }
	owned := func() *gorm.DB {
		return db.WithContext(ctx).Where("owner_id=?", in.Target).Order("id").Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var staged []entity.StudentMediaReservation
	if err := owned().Find(&staged).Error; err != nil {
		return nil, err
	}
	for _, item := range staged {
		key := "media-staging/" + item.ID
		if !imageinput.IsAccountObjectKey("staging", key) {
			return nil, command.ErrUnavailable
		}
		// COS 表单按秒过期。保留整个截止秒，防止同秒再次上传。
		after := item.UploadUntil.UTC().Truncate(time.Second).Add(time.Second)
		record(objectSpec{Domain: "staging", Key: key, AssetID: item.ID, After: after})
	}
	var cards []entity.Asset
	if err := owned().Where("status<>'deleted'").Find(&cards).Error; err != nil {
		return nil, err
	}
	for _, card := range cards {
		var envelope securedata.Envelope
		if card.Purpose != "student_card" || json.Unmarshal(card.EncryptedObjectKey, &envelope) != nil {
			return nil, command.ErrUnavailable
		}
		raw, err := s.codec.Decrypt(ctx, securedata.Binding{Purpose: "student_card_key", ObjectID: card.ID, Version: 1}, envelope)
		if err != nil {
			return nil, err
		}
		key := string(raw)
		clear(raw)
		if !validID(key) {
			return nil, command.ErrUnavailable
		}
		record(objectSpec{Domain: "student_card", Key: key, Version: card.ObjectVersion, AssetID: card.ID, After: releaseAfter(card.StudentCardCleanupAt, nil, time.Time{})})
	}
	var avatars []entity.AccountAvatar
	if err := owned().Find(&avatars).Error; err != nil {
		return nil, err
	}
	for _, a := range avatars {
		if a.ObjectKey != "avatars/"+a.ID+".png" {
			return nil, command.ErrUnavailable
		}
		record(objectSpec{Domain: "avatar", Key: a.ObjectKey, Version: a.ObjectVersion, AssetID: a.ID, After: releaseAfter(a.UploadUntil, a.CleanupStartedAt, a.RemovableAfter)})
	}
	for _, kind := range []string{"wish", "whisper"} {
		model := any(&entity.WishImage{})
		if kind == "whisper" {
			model = &entity.WhisperImage{}
		}
		// 两表共用同一组存储字段，不读取暂存图片密文。
		var rows []struct {
			ID, ObjectKey, ObjectVersion, ThumbnailVersion, PreviewVersion string
			UploadUntil, CleanupStartedAt                                  *time.Time
			RemovableAfter                                                 time.Time
		}
		if err := owned().Model(model).Select("id,object_key,object_version,thumbnail_version,preview_version,upload_until,cleanup_started_at,removable_after").Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			keys := imageinput.ContentObjectKeysForRemoval(kind, r.ObjectKey)
			if len(keys) == 0 || (r.ObjectKey != imageinput.ContentObjectKey(kind, r.ID) && r.ObjectKey != kind+"-images/"+r.ID) {
				return nil, command.ErrUnavailable
			}
			versions := []string{r.ObjectVersion, r.ThumbnailVersion, r.PreviewVersion, ""}
			for index, key := range keys {
				record(objectSpec{Domain: kind, Key: key, Version: versions[index], AssetID: r.ID, After: releaseAfter(r.UploadUntil, r.CleanupStartedAt, r.RemovableAfter)})
			}
		}
	}
	return inventory, nil
}

func releaseAfter(upload, cleanup *time.Time, deadline time.Time) time.Time {
	// 未装配图片的常规保存期限不限制账号注销，仍须等独占上传或回收租约结束。
	after := time.Unix(0, 0).UTC()
	if upload != nil && upload.After(after) {
		after = upload.UTC()
	}
	if cleanup != nil && deadline.After(after) {
		after = deadline.UTC()
	}
	return after
}

// stageObjects 在清理普通资产与账号的同一事务中登记进度。若数据库回滚，
// 已持久化的清单在重试或恢复时与当时出现的对象取并集，不以新快照覆盖旧依据。
func (s *Service) stageObjects(ctx context.Context, db *gorm.DB, in Intent) (objectManifest, error) {
	journal, ok := s.journal.(manifestJournal)
	if !ok {
		return nil, command.ErrUnavailable
	}
	additions, err := s.inventory(ctx, db, in)
	if err != nil {
		return nil, err
	}
	objects, hash, err := journal.manifest(ctx, in, additions)
	if err != nil {
		return nil, err
	}
	if err = db.Where("job_id=?", in.ID).Delete(&entity.DeletionObjectItem{}).Error; err != nil {
		return nil, err
	}
	items := make([]entity.DeletionObjectItem, 0, len(objects))
	for token, o := range objects {
		key, e := hex.DecodeString(token)
		if e != nil || token != s.itemToken(in.ID, o) {
			return nil, command.ErrUnavailable
		}
		items = append(items, entity.DeletionObjectItem{JobID: in.ID, ItemHash: key, AvailableAt: o.After})
	}
	if len(items) > 0 {
		if err = db.CreateInBatches(items, 256).Error; err != nil {
			return nil, err
		}
	}
	err = db.Model(&entity.DeletionJob{}).Where("job_id=?", in.ID).
		Updates(map[string]any{"manifest_hash": hash, "objects_verified": false}).Error
	return objects, err
}

// releaseInventory 把对象清理权交给已封存的任务，消除与常规孤儿清理器的竞争。
// 仍被其他主体或正文引用的图片不得移交，事务回滚后保留原关联并告警。
func releaseInventory(db *gorm.DB, objects objectManifest) error {
	ids := map[string][]string{}
	for _, o := range objects {
		ids[o.Domain] = append(ids[o.Domain], o.AssetID)
	}
	for _, group := range []struct {
		kind  string
		model any
	}{
		{"avatar", &entity.AccountAvatar{}}, {"wish", &entity.WishImage{}}, {"whisper", &entity.WhisperImage{}},
	} {
		if len(ids[group.kind]) == 0 {
			continue
		}
		if err := db.Where("id IN ? AND owner_id IS NULL", ids[group.kind]).Delete(group.model).Error; err != nil {
			return err
		}
	}
	return nil
}
