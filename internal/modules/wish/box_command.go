package wish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/publishingpolicy"
	"github.com/calm195/liyuanci-backend-go/internal/platform/imageinput"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

type boxPayload struct {
	// 旧稿未记录微信复核结论，不能将缺失值解释成检测通过。
	WeChatManualReview *bool                       `json:",omitempty"`
	Identity           *contentquery.IdentityInput `json:",omitempty"`
	IdentityVersion    int                         `json:",omitempty"`
	Body               string
	Rejection          string
	Images             []string
	Label              string
	Data               []byte
	Thumbnail, Preview []byte
}

func (s *Service) boxDecode(ctx context.Context, row boxRow) (p boxPayload, err error) {
	var env securedata.Envelope
	if err = json.Unmarshal(row.Payload, &env); err != nil {
		return
	}
	b, err := s.codec.Decrypt(ctx, securedata.Binding{Purpose: "task_box_" + row.Type, ObjectID: row.ID, Version: uint64(row.Revision)}, env)
	if err != nil {
		return
	}
	defer clear(b)
	err = json.Unmarshal(b, &p)
	return
}

func boxEntry(db *gorm.DB, id string) (row boxRow, err error) {
	err = boxError(db.Take(&row, "id=?", id).Error)
	return
}

func boxEventOp(op string) bool { return op == "create" || op == "update" || op == "toggle" }

// boxParticipants 先发现心愿所有者和关联作者，让命令引擎按统一顺序锁账号与心愿。
func boxParticipants(ctx context.Context, db *gorm.DB, r BoxRequest) (command.Discovery, error) {
	if boxEventOp(r.Op) {
		return command.Discovery{}, nil
	}
	id := r.ID
	var users []string
	if r.Op != "task" && r.Op != "resolve" {
		row, err := boxEntry(db, id)
		if err != nil {
			return command.Discovery{}, err
		}
		id = row.WishID
		users = append(users, row.AuthorID)
		// 举报可能指向反馈或回复，锁计划必须同时包含上级任务作者。
		for depth := 0; row.ParentID != nil; depth++ {
			if depth >= 2 {
				return command.Discovery{}, command.ErrInvalid
			}
			parent, err := boxEntry(db, *row.ParentID)
			if err != nil {
				return command.Discovery{}, err
			}
			users = append(users, parent.AuthorID)
			row = parent
		}
	}
	d, err := DiscoverWishComment(ctx, db, id, "", nil, nil)
	d.Accounts = append(d.Accounts, users...)
	return d, err
}

// BoxWrite 将审核、回执、封键及实际结果放在同一根事务中。
func (s *Service) BoxWrite(ctx context.Context, r BoxRequest, in BoxInput) (result any, err error) {
	if command.TaskBoxWritesPaused(ctx, r.Op) {
		return nil, command.ErrUnavailable
	}
	review := r.Op == "decision" || r.Op == "retry_screen"
	if review && in.ExpectedVersion < 1 {
		return nil, command.ErrInvalid
	}
	if r.Op == "resolve" || r.Op == "private_resolve" {
		if r.Op == "resolve" {
			r.ID = in.WishID
		}
		if !validCommandKey(in.Key) {
			return nil, command.ErrInvalid
		}
		r.Key = in.Key
	}
	if r.Op != "create" && !validWishID(r.ID) {
		return nil, command.ErrInvalid
	}
	d := command.Definition{Kind: "task_box." + r.Op, Method: r.Method, ResourcePath: r.Path, RetainReceipt: true, ActorKind: "student", Access: command.Ordinary}
	if boxEventOp(r.Op) || review {
		d.ActorKind = "admin"
		d.Access = ""
		d.AdminPermission = func(ctx context.Context, tx *command.Tx) error { return boxAdmin(ctx, tx.DB(), r) }
	}
	d.Discover = func(ctx context.Context, db *gorm.DB, _ command.Subject) (command.Discovery, error) {
		return boxParticipants(ctx, db, r)
	}
	d.Authorize = func(context.Context, *command.Tx) error { return nil }
	d.Apply = func(ctx context.Context, tx *command.Tx) (string, error) {
		if boxEventOp(r.Op) {
			return saveBoxEvent(tx, r, in)
		}
		return s.applyBox(ctx, tx, r, in)
	}
	d.Resolve = func(ctx context.Context, tx *command.Tx, id string) error {
		if boxEventOp(r.Op) {
			var e boxEvent
			if err := tx.DB().Take(&e, "id=?", id).Error; err != nil {
				return boxError(err)
			}
			if _, v, ok := tx.ResultVersion(); ok && v != e.Version {
				return command.ErrVersionConflict
			}
			if err := tx.SetResultVersion(e.ID, e.Version); err != nil {
				return err
			}
			result = viewEvent(e, tx.Now())
			return nil
		}
		row, err := boxEntry(tx.DB(), id)
		if err != nil {
			return err
		}
		if !review && row.AuthorID != tx.Actor().ID {
			return command.ErrNotFound
		}
		if r.Op == "private_resolve" && row.Type == "seal" {
			result = boxMap{"id": r.ID, "status": "not_accepted", "version": row.Revision}
			return nil
		}
		if review {
			if _, v, ok := tx.ResultVersion(); ok && v != row.Version {
				return command.ErrVersionConflict
			}
			if err := tx.SetResultVersion(row.ID, row.Version); err != nil {
				return err
			}
		}
		result = boxReceipt(row, review)
		return nil
	}
	_, err = s.engine.Execute(ctx, d, command.Input{RequestID: r.RID, Token: r.Token, IdempotencyKey: r.Key, Request: []string{r.ID, s.commentDigest(in), s.commentDigest(in.Data)}})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func boxReceipt(row boxRow, admin bool) boxMap {
	state := row.Status
	version := row.Version
	if !admin && row.Type == "task" {
		// 状态接口不披露审核使操作版本增加的次数。公开任务另取当前可操作版本。
		version = row.Revision
		if state == "pending" || state == "approved" {
			state = "submitted"
		}
	}
	out := boxMap{"id": row.ID, "status": state, "version": version}
	if admin {
		out["type"] = row.Type
	}
	return out
}

func boxLive(row boxRow, now time.Time) bool {
	return row.Screening == "clear" && row.Status == "approved" && row.VisibleFrom != nil && !now.Before(*row.VisibleFrom)
}

func (s *Service) applyBox(ctx context.Context, tx *command.Tx, r BoxRequest, in BoxInput) (string, error) {
	db := tx.DB().WithContext(ctx)
	actor := tx.Actor().ID
	var target boxRow
	var err error
	wishID := r.ID
	if r.Op != "task" && r.Op != "resolve" {
		// 内容筛查只锁任务行，必须在同一行锁下重读隔离状态及正文代次。
		target, err = boxEntry(db.Clauses(clause.Locking{Strength: "UPDATE"}), r.ID)
		if err != nil {
			return "", err
		}
		wishID = target.WishID
	}
	a, err := readAggregate(ctx, db, wishID, false)
	if err != nil {
		return "", boxError(err)
	}
	w := a.row
	if w.TaskBoxEventID == nil {
		return "", command.ErrNotFound
	}
	var event boxEvent
	if err = db.Clauses(clause.Locking{Strength: "SHARE"}).Take(&event, "id=?", *w.TaskBoxEventID).Error; err != nil {
		return "", boxError(err)
	}
	var now time.Time
	if err = db.Raw("SELECT clock_timestamp()").Scan(&now).Error; err != nil {
		return "", err
	}
	row := boxRow{ID: uuid.NewString(), WishID: w.ID, AuthorID: actor, Version: 1, Revision: 1, Type: r.Op, Status: "pending", CreatedAt: now}
	if r.Op == "task" || r.Op == "resolve" {
		digest := s.commentDigest([]string{"box", actor, w.ID, r.Key})
		row.Receipt = &digest
		var original boxRow
		err = db.Select("id").Where("author_id=? AND wish_id=? AND receipt=?", actor, w.ID, digest).Take(&original).Error
		if err == nil {
			if r.Op == "resolve" {
				return original.ID, nil
			}
			return "", command.ErrConflict
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return "", err
		}
		if r.Op == "resolve" {
			if actor == w.OwnerID {
				return "", command.ErrForbidden
			}
			if _, err = s.publicContent(ctx, r.RID, now, a); err != nil {
				return "", err
			}
			if denied, e := blocked(ctx, db, actor, w.OwnerID); e != nil {
				return "", e
			} else if denied {
				return "", command.ErrNotFound
			}
			row.Type = "seal"
			row.Status = "not_accepted"
			return row.ID, db.Create(&row).Error
		}
	}
	if r.Op == "private_resolve" {
		return s.resolvePrivateEdit(db, actor, target, r.Key, now)
	}
	if r.Op == "withdraw" || r.Op == "unfeedback" {
		if actor != target.AuthorID || r.Op == "withdraw" && target.Type != "task" && target.Type != "reply" || r.Op == "unfeedback" && target.Type != "feedback" {
			return "", command.ErrForbidden
		}
		// 封存回执只公开正文代次。过 T 仍在重审时，仍能用同代次回执撤回。
		expected := target.Version
		if target.Type == "task" && !boxLive(target, now) {
			expected = target.Revision
		}
		if expected != in.ExpectedVersion {
			return "", command.ErrVersionConflict
		}
		if target.Status == "withdrawn" || target.Status == "removed" {
			return "", command.ErrConflict
		}
		updates := boxMap{"status": "withdrawn", "version": target.Version + 1,
			"screen_attempts": 0, "screen_next_at": nil, "screen_attention": false}
		if target.Type != "task" || !boxLive(target, now) {
			updates["visible_from"] = nil
		}
		return target.ID, db.Model(&target).Updates(updates).Error
	}
	if _, err = s.publicContent(ctx, r.RID, now, a); err != nil {
		return "", err
	}
	if r.Op == "private_edit" {
		return s.editPrivateCard(ctx, tx, r, in, a, target, event, now)
	}
	if r.Op == "retry_screen" {
		return s.retryScreen(ctx, tx, event, target, in)
	}
	if r.Op == "decision" {
		return s.decideBox(ctx, tx, event, target, in, now)
	}
	allowed, err := wishCommentActorAllowed(ctx, db, actor, w.OwnerID, now)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", command.ErrForbidden
	}
	if _, err = publishingpolicy.AdmitStudent(ctx, tx, publishingpolicy.Comment); err != nil {
		return "", err
	}
	var recent int64
	if err = db.Model(&boxRow{}).Where("author_id=? AND created_at>? AND type=?", actor, now.Add(-10*time.Minute), r.Op).Count(&recent).Error; err != nil {
		return "", err
	}
	if recent >= 20 {
		return "", command.ErrConflict
	}
	p := boxPayload{Body: in.Body, Label: "匿名同学"}
	if r.Op == "task" {
		var kinds []string
		if err = json.Unmarshal(event.Kinds, &kinds); err != nil {
			return "", err
		}
		if actor == w.OwnerID {
			return "", command.ErrForbidden
		}
		if TaskBoxPhase(event, now) != "collecting" || in.EventVersion != event.Version || in.ExpectedPostVersion != w.Version {
			return "", command.ErrVersionConflict
		}
		if in.SealedPreviewVersion == nil {
			return "", command.ErrClientUpgradeRequired
		}
		if *in.SealedPreviewVersion != 1 || in.Identity == nil || in.ExpectedProfileVersion < 1 {
			return "", command.ErrInvalid
		}
		quota, err := boxQuota(db, w.ID, actor)
		if err != nil {
			return "", err
		}
		if quota.Remaining == 0 {
			return "", command.ErrTaskBoxCardLimit
		}
		row.SealedPreviewVersion = in.SealedPreviewVersion
		if !slices.Contains(kinds, in.Kind) {
			return "", command.ErrInvalid
		}
		row.Kind = in.Kind
		if err = s.boxIdentity(ctx, tx, in, &row, &p); err != nil {
			return "", err
		}
	} else {
		if !boxLive(target, now) || target.Type != "task" && !(r.Op == "report" && slices.Contains([]string{"feedback", "reply"}, target.Type)) {
			return "", command.ErrConflict
		}
		if in.ExpectedVersion != target.Version {
			return "", command.ErrVersionConflict
		}
		var visible int64
		if err = boxVisible(db, a, actor, now).Where("id=?", target.ID).Count(&visible).Error; err != nil {
			return "", err
		}
		if visible != 1 {
			return "", command.ErrNotFound
		}
		if err = boxCheckTarget(ctx, db, target, actor, w.OwnerID, now); err != nil {
			return "", err
		}
		row.ParentID = &target.ID
		row.ParentVersion = target.Revision
		switch r.Op {
		case "edit":
			if actor != target.AuthorID || !w.CommentsOpen {
				return "", command.ErrForbidden
			}
			prior, err := s.boxDecode(ctx, target)
			if err != nil {
				return "", err
			}
			labels, err := s.boxLabels(ctx, db, []boxRow{target}, now)
			if err != nil {
				return "", err
			}
			if prior.Identity != nil && prior.Identity.Mode == "semi" && !labels.valid(target.AuthorID, prior.Identity) {
				return "", command.ErrCommentProfileConflict
			}
			p.Label = labels.label(target, prior)
			p.Identity = prior.Identity
			p.IdentityVersion = prior.IdentityVersion
			row = target
			row.Version++
			row.Revision++
			row.VisibleFrom = nil
			row.Status = "pending"
		case "reply":
			if !w.CommentsOpen {
				return "", command.ErrConflict
			}
			if actor == w.OwnerID && in.Identity == nil {
				p.Label = "愿主"
				p.Identity = &contentquery.IdentityInput{Mode: "owner"}
				p.IdentityVersion = 1
			}
			if err = s.boxIdentity(ctx, tx, in, &row, &p); err != nil {
				return "", err
			}
		case "report":
			p.Body = in.Reason
		case "feedback", "image":
			if actor != w.OwnerID {
				return "", command.ErrForbidden
			}
			if r.Op == "image" {
				in.Key = r.Key
				return s.boxUpload(ctx, tx, row, in)
			}
			if err = checkBoxImages(db, target, actor, in.Images); err != nil {
				return "", err
			}
			p.Images = in.Images
			if p.Images == nil {
				p.Images = []string{}
			}
			row.ImageRefs, err = json.Marshal(p.Images)
			if err != nil {
				return "", err
			}
			p.Label = "愿主"
		default:
			return "", command.ErrInvalid
		}
	}
	if !boxText(p.Body, 500) {
		return "", command.ErrInvalid
	}
	if err = s.checkBoxText(ctx, tx, &p); err != nil {
		return "", err
	}
	// 当前稿的微信复核结论与正文一起保存，由内容进程完成词库分流。
	row.Screening = "queued"
	row.ScreenAttempts, row.ScreenNextAt, row.ScreenAttention = 0, nil, false
	row.Payload, err = s.encryptCommentField(ctx, "task_box_"+row.Type, row.ID, row.Revision, p)
	if err != nil {
		return "", err
	}
	return row.ID, db.Save(&row).Error
}

func checkBoxImages(db *gorm.DB, target boxRow, actor string, ids []string) error {
	if len(ids) > 3 {
		return command.ErrInvalid
	}
	var count int64
	if err := db.Model(&boxRow{}).Where("parent_id=? AND parent_version=? AND type='feedback' AND status IN ('pending','approved')", target.ID, target.Revision).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return command.ErrConflict
	}
	for i, id := range ids {
		if !validWishID(id) || slices.Contains(ids[:i], id) {
			return command.ErrInvalid
		}
	}
	if len(ids) == 0 {
		return nil
	}
	// 图片引用与回收在同一行锁上串行，按 ID 取锁，避免多图顺序造成死锁。
	var images []boxRow
	if err := db.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id IN ? AND parent_id=? AND parent_version=? AND author_id=? AND type='image' AND status='approved'", ids, target.ID, target.Revision, actor).
		Order("id").Find(&images).Error; err != nil {
		return err
	}
	if len(images) != len(ids) {
		return command.ErrInvalid
	}
	return nil
}

func (s *Service) boxUpload(ctx context.Context, tx *command.Tx, row boxRow, in BoxInput) (string, error) {
	if s.imageScanner == nil || s.imageBudget == nil {
		return "", command.ErrUnavailable
	}
	var timings imageinput.ContentImageTimings
	img, err := s.imageBudget.Normalize(ctx, bytes.NewReader(in.Data), in.Media, ImageMaxBytes, &timings)
	if err != nil {
		return "", err
	}
	defer img.Clear()
	ok, err := s.imageScanner.Scan(ctx, img.Data, img.Media)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", command.ErrInvalid
	}
	// 同一次确认在微信异步检查完成前可能被重试，始终复用同一个检测编号。
	row.ID = uuid.NewSHA1(uuid.NameSpaceURL, []byte(s.commentDigest([]string{row.AuthorID, *row.ParentID, in.Key, s.commentDigest(img.Data)}))).String()
	if s.publicImage != nil {
		if err = s.publicImage(ctx, row.AuthorID, "task_box:"+row.ID, 3, img.Data); err != nil {
			return "", err
		}
	}
	row.Kind = img.Media
	row.Screening = "clear"
	row.Status = "approved"
	thumb, preview, err := imageinput.PrivateContentVariants(img.Data)
	if err != nil {
		return "", err
	}
	defer clear(thumb)
	defer clear(preview)
	row.Payload, err = s.encryptCommentField(ctx, "task_box_image", row.ID, 1, boxPayload{Data: img.Data, Thumbnail: thumb, Preview: preview})
	if err != nil {
		return "", err
	}
	return row.ID, tx.DB().Create(&row).Error
}

func boxCheckTarget(ctx context.Context, db *gorm.DB, row boxRow, actor, owner string, now time.Time) error {
	allowed, err := wishCommentActorAllowed(ctx, db, row.AuthorID, owner, now)
	if err != nil {
		return err
	}
	if !allowed {
		return command.ErrNotFound
	}
	if actor != "" {
		denied, err := blocked(ctx, db, actor, row.AuthorID)
		if err != nil {
			return err
		}
		if denied {
			return command.ErrNotFound
		}
	}
	if row.ParentID != nil {
		parent, err := boxEntry(db, *row.ParentID)
		if err != nil {
			return err
		}
		// 撤回楼的剩余公开回复仍可举报，原楼正文保持隐藏。
		tombstone := actor != "" && row.Type == "reply" && parent.Status == "withdrawn" && parent.VisibleFrom != nil && !now.Before(*parent.VisibleFrom)
		if parent.Type != "task" || (!boxLive(parent, now) && !tombstone) || parent.Revision != row.ParentVersion {
			return command.ErrConflict
		}
		var permitted int64
		if err := boxAudience(db, actor, now).Where("id=?", parent.ID).Count(&permitted).Error; err != nil {
			return err
		}
		if permitted != 1 {
			return command.ErrNotFound
		}
		return boxCheckTarget(ctx, db, parent, actor, owner, now)
	}
	return nil
}

func (s *Service) decideBox(ctx context.Context, tx *command.Tx, e boxEvent, row boxRow, in BoxInput, now time.Time) (string, error) {
	if !slices.Contains([]string{"feedback", "task", "report", "reply"}, row.Type) {
		return "", command.ErrInvalid
	}
	if row.Screening != "clear" {
		return "", command.ErrConflict
	}
	if row.Version != in.ExpectedVersion {
		return "", command.ErrVersionConflict
	}
	db := tx.DB()
	var reviewable int64
	if err := boxReviewScope(db, now).Where("id=?", row.ID).Count(&reviewable).Error; err != nil {
		return "", err
	}
	if reviewable != 1 {
		return "", command.ErrVersionConflict
	}
	switch in.Decision {
	case "approve", "reject":
		if row.Status != "pending" {
			return "", command.ErrConflict
		}
		if in.Decision == "reject" {
			if !boxText(in.Reason, 500) {
				return "", command.ErrInvalid
			}
			if row.Type == "feedback" {
				// 只将反馈的可披露驳回理由放入本人密文，危机和任务审核记录不经该通道回显。
				p, err := s.boxDecode(ctx, row)
				if err != nil {
					return "", err
				}
				p.Rejection = in.Reason
				row.Payload, err = s.encryptCommentField(ctx, "task_box_feedback", row.ID, row.Revision, p)
				if err != nil {
					return "", err
				}
			}
			row.Status = "rejected"
		} else {
			if row.Type == "report" {
				return "", command.ErrInvalid
			}
			var w entity.Wish
			if err := db.Take(&w, "id=?", row.WishID).Error; err != nil {
				return "", err
			}
			if err := approveBoxEntry(ctx, db, &row, w.OwnerID, e.OpensAt, now); err != nil {
				return "", err
			}
		}
	case "remove":
		if row.Status != "approved" && !(row.Type == "report" && row.Status == "pending") {
			return "", command.ErrConflict
		}
		if !boxText(in.Reason, 500) {
			return "", command.ErrInvalid
		}
		if row.Type == "report" {
			res := db.Model(&boxRow{}).Where("id=? AND revision=? AND status='approved'", *row.ParentID, row.ParentVersion).Updates(boxMap{"status": "removed", "version": gorm.Expr("version+1"), "visible_from": nil})
			if res.Error != nil {
				return "", res.Error
			}
			if res.RowsAffected != 1 {
				return "", command.ErrVersionConflict
			}
		}
		row.Status = "removed"
		row.VisibleFrom = nil
	default:
		return "", command.ErrInvalid
	}
	row.Version++
	if err := db.Save(&row).Error; err != nil {
		return "", err
	}
	id := uuid.NewString()
	snapshot, err := s.encryptCommentField(ctx, "task_box_decision", id, 1, in.Reason)
	if err != nil {
		return "", err
	}
	return row.ID, db.Create(&entity.TaskBoxLog{ID: id, EventID: e.ID, EntryID: &row.ID, AdminID: tx.Actor().ID, Action: in.Decision, Version: row.Version, Snapshot: snapshot, CreatedAt: tx.Now()}).Error
}

// boxIdentity 对投递和楼内回复执行同一份署名校验，不能用任意标签替代当前账号的身份快照。
func (s *Service) boxIdentity(ctx context.Context, tx *command.Tx, in BoxInput, row *boxRow, p *boxPayload) error {
	if in.Identity == nil {
		if in.ExpectedProfileVersion != 0 {
			return command.ErrInvalid
		}
		if p.Identity == nil {
			p.Identity = &contentquery.IdentityInput{Mode: "generic"}
			p.IdentityVersion = 1
		}
		return nil
	}
	db, actor := tx.DB(), tx.Actor().ID
	if s.commentIdentities == nil {
		return command.ErrModeUnavailable
	}
	snap, err := s.commentIdentities.CommentSnapshot(ctx, tx, *in.Identity, in.ExpectedProfileVersion)
	if err != nil {
		return err
	}
	p.Identity = &snap.IdentityInput
	p.IdentityVersion = 1
	if snap.Mode == "named" {
		if snap.NicknameVersion == nil {
			return command.ErrNicknameNotReady
		}
		var name string
		if err := db.Raw(`SELECT n.public_label FROM public.whisper_nickname_versions n WHERE n.account_id=? AND n.nickname_version=? AND n.review_state='approved' AND n.revoked_at IS NULL AND n.public_label IS NOT NULL AND NOT EXISTS (SELECT 1 FROM public.content_restrictions x WHERE x.content_id=n.content_registry_id AND x.active) AND NOT EXISTS(SELECT 1 FROM public.privacy_holds h WHERE h.target_kind='whisper_nickname' AND h.target_id=n.content_registry_id AND h.status='active')`, actor, *snap.NicknameVersion).Scan(&name).Error; err != nil {
			return err
		}
		if name == "" {
			return command.ErrNicknameNotReady
		}
		p.Label = name
		row.NicknameVersion = snap.NicknameVersion
	} else {
		raw, _ := json.Marshal(boxMap{"mode": snap.Mode, "label": snap.ProfileNickname, "tags": snap.Tags})
		identity, err := s.commentIdentities.WishCommentIdentity(ctx, db, actor, raw)
		if err != nil {
			return err
		}
		p.Label = identity.Label
	}
	return nil
}

// checkBoxText 新稿和改稿均复核本版正文和用户署名，任一字段需复核就保留人工待审。
func (s *Service) checkBoxText(ctx context.Context, tx *command.Tx, p *boxPayload) error {
	manual, err := s.publicText.ForReview(ctx, tx, 2, p.Body)
	if err != nil {
		return err
	}
	if p.Identity != nil && p.Identity.Mode != "owner" && p.Identity.Mode != "generic" {
		labelManual, err := s.publicText.ForReview(ctx, tx, 2, p.Label)
		if err != nil {
			return err
		}
		manual = manual || labelManual
	}
	p.WeChatManualReview = &manual
	return nil
}

// retryScreen 只允许审核岗位在原载荷修复后通过内部命令重新排队，不对外注册路由。
// 调用方已锁定行并复核父愿。推进操作版本阻止旧失败在尝试次数清零后再次生效。
func (s *Service) retryScreen(ctx context.Context, tx *command.Tx, event boxEvent, row boxRow, in BoxInput) (string, error) {
	if row.Version != in.ExpectedVersion || row.Revision != in.ExpectedRevision {
		return "", command.ErrVersionConflict
	}
	if !row.ScreenAttention || row.Status != "pending" || row.Screening != "queued" {
		return "", command.ErrConflict
	}
	if !boxText(in.Reason, 500) {
		return "", command.ErrInvalid
	}
	payload, e := s.boxDecode(ctx, row)
	if e != nil || payload.Body == "" {
		return "", command.ErrUnavailable
	}
	id := uuid.NewString()
	snapshot, e := s.encryptCommentField(ctx, "task_box_decision", id, 1, in.Reason)
	if e != nil {
		return "", e
	}
	row.Version++
	if e = tx.DB().Model(&row).Updates(boxMap{
		"screen_attempts": 0, "screen_next_at": nil, "screen_attention": false, "version": row.Version,
	}).Error; e != nil {
		return "", e
	}
	return row.ID, tx.DB().Create(&entity.TaskBoxLog{
		ID: id, EventID: event.ID, EntryID: &row.ID, AdminID: tx.Actor().ID, Action: "retry_screen",
		Version: row.Version, Snapshot: snapshot, CreatedAt: tx.Now(),
	}).Error
}
