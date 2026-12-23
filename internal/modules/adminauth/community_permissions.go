package adminauth

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

const (
	// ManageGuideRecommendations 授权维护攻略推荐及显示数量。
	ManageGuideRecommendations = "guide_recommendations"
	// ManageHomeBanners 授权配置首页轮播。
	ManageHomeBanners = "banner_configuration"
	// ManageCollectionEvents 授权编辑和发布征集活动。
	ManageCollectionEvents = "activity_configuration"
	// ManageShareConfiguration 授权查看发布历史、编辑和保存分享草稿。
	ManageShareConfiguration = "share_configuration"
	// ReadShareHistory 仅授权查阅已发布分享配置和发布历史。
	ReadShareHistory = "share_history"
)

// CommunityPermissionsInput 携带完整权限集合和本轮账号版本。
type CommunityPermissionsInput struct {
	Permissions     []string `json:"permissions"`
	Reason          string   `json:"reason"`
	ExpectedVersion int64    `json:"expected_version"`
}

func grantableCommunityPermission(permission string) bool {
	return slices.Contains([]string{
		ManageGuideRecommendations, ManageHomeBanners, ManageCollectionEvents,
		"task_box_configuration", "task_box_history", ManageShareConfiguration, ReadShareHistory,
	}, permission)
}

func readCommunityPermissions(ctx context.Context, db *gorm.DB, id string) ([]string, error) {
	var row struct {
		Permissions []byte
	}
	err := db.WithContext(ctx).Table("public.admin_accounts AS a").
		Select("coalesce(to_jsonb(a)->'community_permissions','[]'::jsonb) AS permissions").
		Where("a.id=?", id).Take(&row).Error
	if err != nil {
		return nil, err
	}
	permissions := []string{}
	err = json.Unmarshal(row.Permissions, &permissions)
	return permissions, err
}

// AuthorizeCommunity 在调用者事务内复核后台会话及当前运营权限。
// 空权限仅开放给原岗位或原收件入口授权，新增任务盒专岗不参与。
func AuthorizeCommunity(ctx context.Context, db *gorm.DB, token, permission string) (command.Actor, error) {
	if permission != "" && !grantableCommunityPermission(permission) {
		return command.Actor{}, command.ErrInvalid
	}
	cred, _, err := authorizedAdminSession(ctx, db, token)
	if err != nil {
		return command.Actor{}, normalize(err)
	}
	account, err := projection(ctx, db, cred.ID)
	if err != nil {
		return command.Actor{}, normalize(err)
	}
	// 旧版社区通用入口只认可原有岗位及三项旧授权，任务盒专岗不能自动取得征集投稿权限。
	legacy := len(account.Roles) > 0 || slices.ContainsFunc(account.CommunityPermissions, func(p string) bool {
		return p == ManageGuideRecommendations || p == ManageHomeBanners || p == ManageCollectionEvents
	})
	if !slices.Contains(account.Roles, "super_admin") &&
		!(permission == "" && legacy) &&
		!slices.Contains(account.CommunityPermissions, permission) {
		return command.Actor{}, command.ErrForbidden
	}
	return command.Actor{
		Subject:   command.Subject{Kind: "admin", ID: account.ID},
		AuthEpoch: cred.AuthEpoch,
		Roles:     account.Roles,
	}, nil
}

// ChangeCommunityPermissions 审计账号授权变更，并让既有会话在下次请求复核权限。
func (s *Service) ChangeCommunityPermissions(ctx context.Context, token, key, rid, target string, in CommunityPermissionsInput) (out Account, err error) {
	start := time.Now()
	defer func() {
		err = normalize(err)
		if err != nil {
			out = Account{}
		}
		s.complete("community_permissions_change", rid, start, err)
	}()
	in.Reason = strings.TrimSpace(in.Reason)
	if !canonicalID(target) || !validKey(key) || in.Permissions == nil || in.ExpectedVersion < 1 ||
		in.Reason == "" || utf8.RuneCountInString(in.Reason) > 500 {
		return out, ErrInvalid
	}
	in.Permissions = slices.Clone(in.Permissions)
	slices.Sort(in.Permissions)
	in.Permissions = slices.Compact(in.Permissions)
	for _, permission := range in.Permissions {
		if !grantableCommunityPermission(permission) {
			return out, ErrInvalid
		}
	}
	d := command.Definition{
		Kind: "admin.account.community_permissions", Method: "PUT",
		ResourcePath: "/api/v1/admin/accounts/" + target + "/community-permissions",
		ActorKind:    "admin", AllowedRoles: []string{"super_admin"},
		Discover: func(context.Context, *gorm.DB, command.Subject) (command.Discovery, error) {
			return command.Discovery{Admins: []string{target}}, nil
		},
		Authorize: func(context.Context, *command.Tx) error { return nil },
		Apply: func(ctx context.Context, tx *command.Tx) (string, error) {
			db := tx.DB().WithContext(ctx)
			current, err := projection(ctx, db, target)
			if err != nil {
				return "", err
			}
			if current.Version != in.ExpectedVersion {
				return "", command.ErrVersionConflict
			}
			before, err := json.Marshal(current.CommunityPermissions)
			if err != nil {
				return "", err
			}
			after, err := json.Marshal(in.Permissions)
			if err != nil {
				return "", err
			}
			if err := db.Model(&entity.AdminAccount{}).Where("id=?", target).Updates(map[string]any{
				"community_permissions": string(after), "version": gorm.Expr("version + 1"),
			}).Error; err != nil {
				return "", err
			}
			action := entity.AdminAccountAction{
				ID: uuid.NewString(), ActorID: tx.Actor().ID, TargetID: target, ActionKind: "community_permissions_change",
				Reason: in.Reason, BeforePermissions: before, AfterPermissions: after,
			}
			return action.ID, db.Create(&action).Error
		},
		Resolve: func(ctx context.Context, tx *command.Tx, id string) error {
			var action entity.AdminAccountAction
			err := tx.DB().WithContext(ctx).Where("id=? AND target_id=? AND action_kind=?", id, target, "community_permissions_change").
				Take(&action).Error
			if err != nil {
				return err
			}
			out, err = projection(ctx, tx.DB(), target)
			return err
		},
	}
	_, err = s.engine.Execute(ctx, d, command.Input{Token: token, IdempotencyKey: key, RequestID: rid, Request: in})
	return out, err
}
