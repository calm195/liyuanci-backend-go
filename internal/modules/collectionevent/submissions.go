package collectionevent

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// SubmissionInput 含投稿人填写的原始文字。
type SubmissionInput struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// StatusInput 是运营人员发出的进度更正命令。
type StatusInput struct {
	Status          string `json:"status"`
	ExpectedVersion int64  `json:"expected_version"`
}

// History 记录单次状态变更。
type History struct {
	FromStatus string    `json:"from_status"`
	ToStatus   string    `json:"to_status"`
	Operator   string    `json:"operator"`
	ChangedAt  time.Time `json:"changed_at"`
	Version    int64     `json:"version"`
}

// Submission 同时返回首次受理事实及当前运营进度。
type Submission struct {
	ID                 string    `json:"id"`
	EventID            string    `json:"event_id"`
	ReceiptNo          string    `json:"receipt_no"`
	AcceptedAt         time.Time `json:"accepted_at"`
	EventTitleAtAccept string    `json:"event_title_at_accept"`
	Title              string    `json:"title"`
	Body               string    `json:"body"`
	Status             string    `json:"status"`
	Version            int64     `json:"version"`
	History            []History `json:"history,omitempty"`
}

// SubmissionPage 区别当前筛选无稿件与活动从未收到稿件。
type SubmissionPage struct {
	Page[Submission]
	EventHasSubmissions bool `json:"event_has_submissions"`
}

func submissionProjection(row entity.CollectionSubmission) Submission {
	return Submission{
		ID: row.ID, EventID: row.EventID, ReceiptNo: row.ReceiptNo, AcceptedAt: row.AcceptedAt.UTC(),
		EventTitleAtAccept: row.EventTitleAtAccept, Title: row.Title, Body: row.Body, Status: row.Status, Version: row.Version,
	}
}

func submissionQuery(db *gorm.DB) *gorm.DB {
	return db.Model(&entity.CollectionSubmission{}).
		Where("EXISTS (SELECT 1 FROM public.accounts a WHERE a.id=collection_submissions.account_id AND a.lifecycle='active')")
}

func submissionRow(db *gorm.DB, id, eventID, student string, lock bool) (row entity.CollectionSubmission, err error) {
	if !validID(id) || eventID != "" && !validID(eventID) {
		return row, command.ErrNotFound
	}
	q := submissionQuery(db).Where("id=?", id)
	if eventID != "" {
		q = q.Where("event_id=?", eventID)
	}
	if student != "" {
		q = q.Where("account_id=?", student)
	}
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err = dbError(q.Take(&row).Error)
	return row, err
}

// Submit 先核原回执，再在活动锁内判断开放时间和配置。
func (s *Service) Submit(ctx context.Context, token, key, rid, eventID string, in SubmissionInput) (out Submission, err error) {
	if !validID(eventID) {
		return out, command.ErrNotFound
	}
	// 请求签名包含原始输入，数据库命令回执只保存摘要和业务结果引用。
	request, err := json.Marshal(in)
	if err != nil {
		return out, command.ErrInvalid
	}
	digest := secretDigest(s.secret, request)
	in.Title, in.Body = strings.TrimSpace(in.Title), strings.TrimSpace(in.Body)
	definition := command.Definition{
		RetainReceipt: true, Kind: "collection.event.submit", Method: "POST",
		ResourcePath: "/api/v1/events/" + eventID + "/submissions", ActorKind: "student", Access: command.Restricted,
		Discover: func(context.Context, *gorm.DB, command.Subject) (command.Discovery, error) {
			return command.Discovery{}, nil
		},
		Authorize: func(context.Context, *command.Tx) error { return nil },
		Apply: func(_ context.Context, tx *command.Tx) (string, error) {
			if err := tx.RequireOrdinary(); err != nil {
				return "", err
			}
			db := tx.DB()
			event, err := eventRow(db, eventID, false, true)
			if err != nil {
				return "", err
			}
			if event.Deleted {
				return "", command.ErrNotFound
			}
			// 受理时间取获得活动锁之后的数据库时钟，避免跨过截止时间仍受理。
			now, err := databaseTime(db)
			if err != nil {
				return "", err
			}
			if !s.eventProjection(event, now, false).CanSubmit {
				return "", command.ErrModeUnavailable
			}
			if !validText(in.Title) || !validText(in.Body) {
				return "", command.ErrInvalid
			}
			id := uuid.NewString()
			row := entity.CollectionSubmission{
				ID: id, EventID: eventID, AccountID: tx.Actor().ID,
				ReceiptNo:  "LY-" + strings.ToUpper(strings.ReplaceAll(id, "-", "")),
				AcceptedAt: now, EventTitleAtAccept: event.Title,
				Title: in.Title, Body: in.Body, Status: "pending", Version: 1,
			}
			return id, db.Create(&row).Error
		},
		Resolve: func(_ context.Context, tx *command.Tx, id string) error {
			row, err := submissionRow(tx.DB(), id, eventID, tx.Actor().ID, false)
			if err == nil {
				out = submissionProjection(row)
			}
			return err
		},
	}
	_, err = s.engine.Execute(ctx, definition, command.Input{Token: token, IdempotencyKey: key, RequestID: rid, Request: digest})
	return out, err
}

func (s *Service) listSubmissions(q *gorm.DB, scope, next string, limit int) (out Page[Submission], err error) {
	if limit < 1 || limit > 50 {
		return out, command.ErrInvalid
	}
	if next != "" {
		point, err := s.decodeCursor(next, scope)
		if err != nil {
			return out, err
		}
		q = q.Where("(accepted_at,id) < (?,?)", point.At, point.ID)
	}
	var rows []entity.CollectionSubmission
	if err := q.Order("accepted_at DESC,id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return out, err
	}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		out.NextCursor = s.encodeCursor(cursor{Scope: scope, At: last.AcceptedAt, ID: last.ID})
	}
	out.Items = make([]Submission, 0, len(rows))
	for _, row := range rows {
		out.Items = append(out.Items, submissionProjection(row))
	}
	return out, nil
}

// MySubmissions 通过当前账号读取独立回执清单。
func (s *Service) MySubmissions(ctx context.Context, token, rid, next string, limit int) (out Page[Submission], err error) {
	err = s.readStudent(ctx, token, rid, func(db *gorm.DB, id string) error {
		q := submissionQuery(db).Where("account_id=?", id)
		var e error
		out, e = s.listSubmissions(q, "me:"+id, next, limit)
		return e
	})
	return out, err
}

// MySubmission 返回该账号持有的回执，无需活动继续收件。
func (s *Service) MySubmission(ctx context.Context, token, rid, id string) (out Submission, err error) {
	err = s.readStudent(ctx, token, rid, func(db *gorm.DB, student string) error {
		row, e := submissionRow(db, id, "", student, false)
		out = submissionProjection(row)
		return e
	})
	return out, err
}

// AdminSubmissions 按活动和处理状态浏览稿件。
func (s *Service) AdminSubmissions(ctx context.Context, token, eventID, status, next string, limit int) (out SubmissionPage, err error) {
	if status == "all" {
		status = ""
	}
	if status != "" && !validStatus(status) {
		return out, command.ErrInvalid
	}
	err = s.admin(ctx, token, "", func(db *gorm.DB, actor command.Actor) error {
		if _, err := eventRow(db, eventID, false, false); err != nil {
			return err
		}
		q := submissionQuery(db).Where("event_id=?", eventID)
		var count int64
		if err := q.Session(&gorm.Session{}).Count(&count).Error; err != nil {
			return err
		}
		out.EventHasSubmissions = count > 0
		if status != "" {
			q = q.Where("status=?", status)
		}
		var err error
		out.Page, err = s.listSubmissions(q, "admin:"+actor.ID+":"+eventID+":"+status, next, limit)
		return err
	})
	return out, err
}

func adminSubmissionDetail(db *gorm.DB, eventID, id string) (Submission, error) {
	row, err := submissionRow(db, id, eventID, "", false)
	if err != nil {
		return Submission{}, err
	}
	out := submissionProjection(row)
	err = db.Table("public.collection_submission_actions AS h").
		Select("h.from_status,h.to_status,coalesce(a.login_name,'运营人员') AS operator,h.changed_at,h.version").
		Joins("JOIN public.admin_accounts a ON a.id=h.admin_id").
		Where("h.submission_id=?", row.ID).Order("h.version").Scan(&out.History).Error
	return out, err
}

// AdminSubmission 按活动归属限制单条稿件详情。
func (s *Service) AdminSubmission(ctx context.Context, token, eventID, id string) (out Submission, err error) {
	err = s.admin(ctx, token, "", func(db *gorm.DB, actor command.Actor) error {
		out, err = adminSubmissionDetail(db, eventID, id)
		return err
	})
	return
}

// SetStatus 更正当前稿件进度且原回执号码不变。
func (s *Service) SetStatus(ctx context.Context, token, key, rid, eventID, id string, in StatusInput) (out Submission, err error) {
	if !validID(eventID) || !validID(id) {
		return out, command.ErrNotFound
	}
	if !validStatus(in.Status) || in.ExpectedVersion < 1 {
		return out, command.ErrInvalid
	}
	path := "/admin/events/" + eventID + "/submissions/" + id
	err = s.adminCommand(ctx, token, key, rid, "PATCH", path, "collection.submission.status", "", in,
		func(tx *command.Tx) (string, error) {
			db := tx.DB()
			row, err := submissionRow(db, id, eventID, "", true)
			if err != nil {
				return "", err
			}
			if row.Version != in.ExpectedVersion {
				return "", command.ErrVersionConflict
			}
			if row.Status == in.Status {
				return row.ID, nil
			}
			change := entity.CollectionSubmissionAction{
				ID: uuid.NewString(), SubmissionID: id, AdminID: tx.Actor().ID,
				FromStatus: row.Status, ToStatus: in.Status, ChangedAt: tx.Now(), Version: row.Version + 1,
			}
			if err := db.Model(&entity.CollectionSubmission{}).Where("id=?", id).
				Updates(map[string]any{"status": in.Status, "version": change.Version}).Error; err != nil {
				return "", err
			}
			return id, db.Create(&change).Error
		},
		func(tx *command.Tx, ref string) error {
			out, err = adminSubmissionDetail(tx.DB(), eventID, ref)
			return err
		})
	return out, err
}
