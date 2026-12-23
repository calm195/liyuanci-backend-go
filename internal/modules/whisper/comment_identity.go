package whisper

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/education"
)

func commentTags(a entity.Account, grades Dictionary, now time.Time) Tags {
	var t Tags
	if json.Unmarshal(a.IdentityTags, &t) != nil {
		return Tags{}
	}
	t.Grade = education.GradeCode(a.EnrollmentYear, a.EducationLevel, a.GradeOverride, t.Grade, now)
	if !slices.ContainsFunc(grades.Items, func(i Item) bool { return i.Code == t.Grade }) {
		t.Grade = ""
	}
	if !slices.Contains([]string{"wushan", "international", "university_town"}, t.Campus) {
		t.Campus = ""
	}
	if !slices.Contains([]string{"male", "female"}, t.Gender) {
		t.Gender = ""
	}
	return t
}

// CommentChoices 仅预览，不在读请求中申请固定码或保存偏好。
func (s *Service) CommentChoices(ctx context.Context, db *gorm.DB, owner string, now time.Time) (any, error) {
	var a entity.Account
	if err := db.WithContext(ctx).Where("id=? AND lifecycle='active'", owner).Take(&a).Error; err != nil {
		return nil, err
	}
	dict := Dictionary{Items: []Item{}}
	if c, e := s.resourcesWithDB(ctx, db); e == nil && c.Grades.Version != nil {
		dict = c.Grades
	}
	tags := commentTags(a, dict, now)
	anon := map[string]any{"state": "unavailable"}
	semi := map[string]any{"state": "unavailable"}
	named := map[string]any{"state": "unset"}
	if s.anonymousOccupancyDir != "" {
		if x, e := s.fixedIdentity(ctx, PublicIdentity{}, "anonymous", a); e == nil {
			anon["state"] = "ready"
			anon["label"] = x.Label
		}
	}
	if dict.Version != nil && tags != (Tags{}) {
		semi["state"] = "ready"
	}
	p, e := preferences(ctx, db, owner)
	if e != nil {
		return nil, e
	}
	if p.ActiveNicknameVersion != nil {
		named["state"] = "unavailable"
		n, e := nicknameRow(ctx, db, owner, *p.ActiveNicknameVersion)
		if e == nil && n.PublicLabel != nil {
			if ok, e := nicknameSafe(ctx, db, n); e == nil && ok {
				named["state"] = "ready"
				named["active"] = map[string]any{"nickname_version": n.NicknameVersion, "label": *n.PublicLabel}
			}
		}
	}
	result := map[string]any{"profile_version": a.Version, "profile_nickname": a.Nickname, "hide_identity_tags": a.HideIdentityTags, "profile_tags": tags, "grade_dictionary": dict, "anonymous": anon, "semi": semi, "named": named}
	if avatar := contentquery.CommentAvatar(ctx, db, owner, true); avatar != "" {
		result["avatar_url"] = avatar
	}
	return result, nil
}

// CommentSnapshot 在写入锁内核对本条选择，资料变化不得静默换名。
func (s *Service) CommentSnapshot(ctx context.Context, tx *command.Tx, input IdentityInput, version int64) (CommentIdentitySnapshot, error) {
	out := CommentIdentitySnapshot{IdentityInput: input}
	var a entity.Account
	if e := tx.DB().Where("id=?", tx.Actor().ID).Take(&a).Error; e != nil {
		return out, e
	}
	if version != a.Version {
		return out, command.ErrCommentProfileConflict
	}
	if e := s.validateIdentity(ctx, tx.DB(), a.ID, input); e != nil {
		return out, e
	}
	if input.Mode == "anonymous" {
		if s.anonymousOccupancyDir == "" {
			return out, ErrModeUnavailable
		}
		if _, e := s.fixedIdentity(ctx, PublicIdentity{}, input.Mode, a); e != nil {
			return out, ErrModeUnavailable
		}
	}
	if input.Mode == "semi" {
		t := *input.Tags
		if t.Gender == "undisclosed" {
			return out, command.ErrInvalid
		}
		// 认证状态只影响发言资格。评论标签一律从本人已有的有效资料里逐项启用。
		c, e := s.resourcesWithDB(ctx, tx.DB())
		if e != nil {
			return out, e
		}
		actual := commentTags(a, c.Grades, tx.Now())
		if actual == (Tags{}) {
			return out, ErrModeUnavailable
		}
		if t.Grade != "" && t.Grade != actual.Grade || t.Campus != "" && t.Campus != actual.Campus || t.Gender != "" && t.Gender != actual.Gender {
			return out, command.ErrInvalid
		}
		out.ProfileNickname = strings.TrimSpace(a.Nickname)
	}
	return out, nil
}

// WishCommentIdentity 按获批身份及当前全局隐藏规则展示心愿评论。
func (s *Service) WishCommentIdentity(ctx context.Context, db *gorm.DB, author string, raw []byte) (PublicIdentity, error) {
	var a entity.Account
	if err := db.WithContext(ctx).Where("id=?", author).Take(&a).Error; err != nil {
		return PublicIdentity{}, err
	}
	var id PublicIdentity
	if json.Unmarshal(raw, &id) != nil {
		return id, command.ErrNotFound
	}
	var dict Dictionary
	if id.Mode == "semi" {
		c, _ := s.resourcesWithDB(ctx, db)
		dict = c.Grades
	}
	final, e := projectIdentity(id, a.HideIdentityTags, dict)
	if e != nil {
		return final, e
	}
	if final.Mode == "semi" && validText(id.Label, 1, 40) {
		final.Label = id.Label
	}
	return s.fixedIdentity(ctx, final, id.Mode, a)
}

// TaskBoxIdentityTags 批量复核半匿名署名可以使用的标签。隐藏或失效时不返回任何个人称呼。
func (s *Service) TaskBoxIdentityTags(ctx context.Context, db *gorm.DB, ids []string, now time.Time) (map[string]contentquery.TaskBoxTagState, error) {
	out := map[string]contentquery.TaskBoxTagState{}
	if len(ids) == 0 {
		return out, nil
	}
	var rows []entity.Account
	if err := db.WithContext(ctx).Select("id,identity_tags,enrollment_year,education_level,grade_override,hide_identity_tags").
		Where("id IN ? AND lifecycle='active'", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return out, nil
	}
	c, err := s.resourcesWithDB(ctx, db)
	if err != nil || c.Grades.Version == nil {
		return out, nil
	}
	for _, a := range rows {
		out[a.ID] = contentquery.TaskBoxTagState{Tags: commentTags(a, c.Grades, now), Hidden: a.HideIdentityTags}
	}
	return out, nil
}

// CommentsEnabled 供组合层判定暖评写入能力，不影响心愿的身份读取。
func (s *Service) CommentsEnabled() bool { return s.config.Enabled }
