package feedback

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

func find(db *gorm.DB, id, owner string) (row entity.Feedback, err error) {
	q := db.Where("id=?", id)
	if owner != "" {
		q = q.Where("account_id=?", owner)
	}
	err = q.Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = command.ErrNotFound
	}
	return
}

func discover(db *gorm.DB, id string) (command.Discovery, error) {
	row, err := find(db, id, "")
	if errors.Is(err, command.ErrNotFound) {
		return command.Discovery{}, nil
	}
	if err != nil {
		return command.Discovery{}, err
	}
	return command.Discovery{
		Accounts:  []string{row.AccountID},
		Resources: []command.Resource{{Kind: command.Feedback, ID: id}},
	}, nil
}

func audit(db *gorm.DB, actor, target, operation string) error {
	return db.Create(&entity.AccessAudit{
		ID: uuid.NewString(), ActorID: actor, SubjectRef: target, Purpose: operation, Outcome: "allowed",
	}).Error
}

func (s *Service) authorize(ctx context.Context, db *gorm.DB, token, kind string, plan command.Discovery) (string, error) {
	if token == "" {
		return "", command.ErrUnauthenticated
	}
	hash := sha256.Sum256([]byte(token))
	var session entity.Session
	if e := db.Where("token_hash=? AND subject_kind=?", hash[:], kind).Take(&session).Error; e != nil {
		if errors.Is(e, gorm.ErrRecordNotFound) {
			return "", command.ErrUnauthenticated
		}
		return "", e
	}
	id := session.SubjectID
	if kind == "admin" {
		plan.Admins = append(plan.Admins, id)
	} else {
		plan.Accounts = append(plan.Accounts, id)
	}
	locked, err := command.LockPlan(ctx, db, plan, s.cfg.LockTimeout)
	if err != nil {
		return "", err
	}
	epoch, err := lookupEpoch(db, locked, kind, id)
	if err != nil {
		return "", err
	}
	if e := db.Clauses(clause.Locking{Strength: "UPDATE"}).Where(
		"id=? AND subject_id=? AND revoked_at IS NULL AND expires_at>? AND auth_epoch=?",
		session.ID, id, locked.Now(), epoch,
	).Take(&session).Error; e != nil {
		if errors.Is(e, gorm.ErrRecordNotFound) {
			return "", command.ErrUnauthenticated
		}
		return "", e
	}
	for _, participant := range plan.Accounts {
		guard, ok := locked.Guard(participant)
		if !ok || guard.Lifecycle != "active" {
			return "", command.ErrNotFound
		}
	}
	if kind == "student" {
		var bans int64
		e := db.Model(&entity.Penalty{}).Where(
			"account_id=? AND action_kind='ban' AND revoked_at IS NULL AND starts_at<=? AND (ends_at IS NULL OR ends_at>?)",
			id, locked.Now(), locked.Now(),
		).Count(&bans).Error
		if e != nil {
			return "", e
		}
		if bans > 0 {
			return "", command.ErrForbidden
		}
	}
	return id, nil
}

func lookupEpoch(db *gorm.DB, tx *command.Tx, kind, id string) (int64, error) {
	if kind == "student" {
		guard, ok := tx.Guard(id)
		if !ok || guard.Lifecycle != "active" {
			return 0, command.ErrUnauthenticated
		}
		return guard.AuthEpoch, nil
	}
	var admin entity.AdminAccount
	if e := db.Select("auth_epoch,status").Where("id=?", id).Take(&admin).Error; e != nil {
		return 0, e
	}
	if admin.Status != "active" {
		return 0, command.ErrUnauthenticated
	}
	var roles []string
	if e := db.Model(&entity.AdminRoleBinding{}).Where("admin_id=?", id).Pluck("role", &roles).Error; e != nil {
		return 0, e
	}
	if !slices.Contains(roles, "review_operator") && !slices.Contains(roles, "super_admin") {
		return 0, command.ErrForbidden
	}
	return admin.AuthEpoch, nil
}

func (s *Service) done(operation, rid string, start time.Time, err *error) {
	result := "success"
	if *err != nil {
		result = "failure"
	}
	s.logger.Info("反馈操作完成", zap.String("operation", operation), zap.String("request_id", rid),
		zap.String("result", result), zap.Duration("duration", time.Since(start)))
}

func (s *Service) ownProjection(ctx context.Context, row entity.Feedback) (out OwnDetail, err error) {
	out.Receipt, out.ResolvedAt = receipt(row), row.ResolvedAt
	out.Body, err = s.open(ctx, row.ID, "feedback_body", row.BodyCipher)
	if err != nil || row.Status != "resolved" {
		return
	}
	reply, err := s.open(ctx, row.ID, "feedback_reply", row.ReplyCipher)
	if err == nil {
		out.Reply = &reply
	}
	return out, err
}

func (s *Service) adminItem(db *gorm.DB, row entity.Feedback, body string) (AdminItem, error) {
	chars := []rune(body)
	summary := body
	if len(chars) > 60 {
		summary = string(chars[:60]) + "…"
	}
	out := AdminItem{Receipt: receipt(row), Summary: summary, ResolvedAt: row.ResolvedAt}
	if row.ResolvedBy != nil {
		var admin entity.AdminAccount
		if e := db.Select("login_name").Where("id=?", *row.ResolvedBy).Take(&admin).Error; e != nil {
			return AdminItem{}, e
		}
		if admin.LoginName == nil {
			name := "运营人员"
			admin.LoginName = &name
		}
		out.ResolvedBy = admin.LoginName
	}
	return out, nil
}

func (s *Service) adminProjection(ctx context.Context, db *gorm.DB, row entity.Feedback) (AdminDetail, error) {
	detail, err := s.ownProjection(ctx, row)
	if err != nil {
		return AdminDetail{}, err
	}
	item, err := s.adminItem(db, row, detail.Body)
	return AdminDetail{AdminItem: item, Body: detail.Body, Reply: detail.Reply}, err
}

// Own 只返回当前账号本人可访问的反馈。
func (s *Service) Own(ctx context.Context, token, rid, id string) (out OwnDetail, err error) {
	defer s.done("feedback.own", rid, time.Now(), &err)
	if !validID(id) {
		return out, command.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		actor, e := s.authorize(ctx, db, token, "student", command.Discovery{})
		if e != nil {
			return e
		}
		row, e := find(db, id, actor)
		if e != nil {
			return e
		}
		out, e = s.ownProjection(ctx, row)
		return e
	})
	if err != nil {
		return OwnDetail{}, err
	}
	return
}

// AdminGet 先验后台权限，再在账号锁下复核目标，读出正文后写入访问审计。
func (s *Service) AdminGet(ctx context.Context, token, rid, id string) (out AdminDetail, err error) {
	defer s.done("feedback.detail", rid, time.Now(), &err)
	if !validID(id) {
		return out, command.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	if e := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		_, e := s.authorize(ctx, db, token, "admin", command.Discovery{})
		return e
	}); e != nil {
		return out, e
	}
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		plan, e := discover(db, id)
		if e != nil {
			return e
		}
		actor, e := s.authorize(ctx, db, token, "admin", plan)
		if e != nil {
			return e
		}
		row, e := find(db, id, "")
		if e != nil {
			return e
		}
		out, e = s.adminProjection(ctx, db, row)
		if e != nil {
			return e
		}
		return audit(db, actor, id, "feedback.detail")
	})
	if err != nil {
		return AdminDetail{}, err
	}
	return
}

// AdminList 按状态分页，分页快照与当前权限复核完成后才返回摘要。
func (s *Service) AdminList(ctx context.Context, token, rid, status string, page, limit int) (out AdminPage, err error) {
	defer s.done("feedback.list", rid, time.Now(), &err)
	if (status != "pending" && status != "resolved") || page < 1 || page > 1000000 || limit < 1 || limit > 50 {
		return out, command.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	var rows []entity.Feedback
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if _, e := s.authorize(ctx, db, token, "admin", command.Discovery{}); e != nil {
			return e
		}
		q := db.Model(&entity.Feedback{}).Select("feedback.*").
			Joins("JOIN public.accounts ON accounts.id=feedback.account_id AND accounts.lifecycle='active'").
			Where("feedback.status=?", status)
		order := "feedback.created_at ASC,feedback.id ASC"
		if status == "resolved" {
			order = "feedback.resolved_at DESC,feedback.id ASC"
		}
		q, meta, e := command.NumberedPage(q, page, limit)
		if e != nil {
			return e
		}
		out.Page, out.Limit, out.Total = meta.Page, meta.PageSize, *meta.Total
		return q.Order(order).Find(&rows).Error
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return AdminPage{}, err
	}
	plan := command.Discovery{}
	for _, row := range rows {
		plan.Accounts = append(plan.Accounts, row.AccountID)
		plan.Resources = append(plan.Resources, command.Resource{Kind: command.Feedback, ID: row.ID})
	}
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		actor, e := s.authorize(ctx, db, token, "admin", plan)
		if errors.Is(e, command.ErrNotFound) {
			return command.ErrVersionConflict
		}
		if e != nil {
			return e
		}
		out.Items = make([]AdminItem, 0, len(rows))
		for _, source := range rows {
			current, e := find(db, source.ID, source.AccountID)
			if e != nil {
				return e
			}
			if current.Version != source.Version || current.Status != source.Status {
				return command.ErrVersionConflict
			}
			body, e := s.open(ctx, source.ID, "feedback_body", source.BodyCipher)
			if e != nil {
				return e
			}
			item, e := s.adminItem(db, source, body)
			if e != nil {
				return e
			}
			if e = audit(db, actor, source.ID, "feedback.list"); e != nil {
				return e
			}
			out.Items = append(out.Items, item)
		}
		return nil
	})
	if err != nil {
		return AdminPage{}, err
	}
	return
}
