package guide

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
)

const recommendationConfigRef = "00000000-0000-4000-8000-000000000001"

// ErrRankChanged 提示分页使用的排序或展示配置已失效，需要重读首页。
var ErrRankChanged = errors.New("推荐榜已更新，请从第一页重新查看")

// RecommendationItem 是推荐工作台使用的公开版本和当前热度。
type RecommendationItem struct {
	ID                  string    `json:"id"`
	Title               string    `json:"title"`
	Version             int64     `json:"version"`
	Recommended         bool      `json:"recommended"`
	InteractionHeat     int64     `json:"interaction_heat"`
	RecommendationBonus int64     `json:"recommendation_bonus"`
	TotalHeat           int64     `json:"total_heat"`
	FirstPublishedAt    time.Time `json:"first_published_at"`
}

// RecommendationPage 附带全局的首页推荐条数和配置版本。
type RecommendationPage struct {
	Page[RankedRecommendation]
	DisplayCount  int   `json:"display_count"`
	ConfigVersion int64 `json:"config_version"`
}

// RankedRecommendation 显示筛选前的全局名次和首页展示状态。
type RankedRecommendation struct {
	RecommendationItem
	Category string `json:"category"`
	Rank     int64  `json:"rank"`
	OnHome   bool   `json:"on_home"`
}

// RecommendationFilters 用于按已审标题、分类和推荐范围筛选。
type RecommendationFilters struct {
	Keyword  string
	Category string
	Scope    string
}

func (f RecommendationFilters) normalized() (RecommendationFilters, error) {
	f.Keyword = strings.ToLower(strings.TrimSpace(f.Keyword))
	if f.Scope == "all" {
		f.Scope = ""
	}
	if (f.Keyword != "" && (!validText(f.Keyword) || utf8.RuneCountInString(f.Keyword) > 160)) ||
		(f.Category != "" && !validCategory(f.Category)) ||
		!slices.Contains([]string{"", "home", "recommended", "available"}, f.Scope) {
		return f, command.ErrInvalid
	}
	return f, nil
}

func (f RecommendationFilters) cursorScope(actor, settingsVersion string) string {
	if f == (RecommendationFilters{}) {
		return actor
	}
	if f.Scope != "home" {
		settingsVersion = ""
	}
	value, _ := json.Marshal([]string{actor, settingsVersion, f.Keyword, f.Category, f.Scope})
	return string(value)
}

// RecommendationInput 表示绑定当前推荐版本的目标布尔状态。
type RecommendationInput struct {
	Recommended     *bool `json:"recommended"`
	ExpectedVersion int64 `json:"expected_version"`
}

// RecommendationSettingsInput 供运营修改首页展示条数。
type RecommendationSettingsInput struct {
	DisplayCount    int   `json:"display_count"`
	ExpectedVersion int64 `json:"expected_version"`
}

// RecommendationSettings 是持久化后的首页展示条数与版本。
type RecommendationSettings struct {
	DisplayCount  int   `json:"display_count"`
	ConfigVersion int64 `json:"config_version"`
}

type rankCursor struct {
	Actor       string
	Heat        int64
	At          time.Time
	ID          string
	Fingerprint string
	Config      int64
}

func readRecommendationSettings(db *gorm.DB, lock bool) (row entity.CommunityGuideRecommendationSetting, err error) {
	q := db.Where("id = 1")
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err = missing(q.Take(&row).Error)
	return
}

func recommendations(db *gorm.DB, snapshot bool) *gorm.DB {
	return liveGuides(db).
		Joins("JOIN public.community_guide_attempts v ON v.id=community_guides.public_attempt AND v.guide_id=community_guides.id AND v.status='approved'").
		Joins(scoreJoins(snapshot)).
		Where("NOT community_guides.hidden AND community_guides.first_published_at IS NOT NULL")
}

func rankQuery(db *gorm.DB) *gorm.DB { return recommendations(db, true) }

const rankingOrder = totalHeatSQL + " DESC, community_guides.first_published_at DESC, community_guides.id ASC"

const recommendationColumns = `community_guides.id, v.title, v.category, community_guides.recommendation_version AS version,
	community_guides.recommended, community_guides.first_published_at,
	` + interactionHeatSQL + ` AS interaction_heat, ` + bonusSQL + ` AS recommendation_bonus, ` + totalHeatSQL + ` AS total_heat`

func rankProjection(db *gorm.DB) *gorm.DB {
	return db.Select(recommendationColumns + ", row_number() OVER (ORDER BY " + rankingOrder + ") AS rank")
}

func (s *Service) rankCursor(point rankCursor) string {
	point.Actor = s.cursorScope("recommendation:" + point.Actor)
	raw, _ := json.Marshal(point)
	return base64.RawURLEncoding.EncodeToString(append(s.digest(raw), raw...))
}

func (s *Service) readRankCursor(encoded, scope string) (rankCursor, error) {
	if len(encoded) > 1024 {
		return rankCursor{}, command.ErrInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(raw) <= sha256.Size {
		return rankCursor{}, command.ErrInvalid
	}
	var point rankCursor
	if !hmac.Equal(raw[:sha256.Size], s.digest(raw[sha256.Size:])) ||
		json.Unmarshal(raw[sha256.Size:], &point) != nil ||
		!validID(point.ID) || point.At.IsZero() || point.Heat < 0 {
		return rankCursor{}, command.ErrInvalid
	}
	actorDigest, decodeErr := base64.RawURLEncoding.DecodeString(point.Actor)
	if decodeErr != nil || len(actorDigest) != sha256.Size {
		return rankCursor{}, command.ErrInvalid
	}
	// 旧作用域摘要包含当时的展示配置，无法反推出历史版本。已验签的旧结构只允许从首批重查。
	if point.Fingerprint == "" && point.Config == 0 {
		return rankCursor{}, ErrRankChanged
	}
	if point.Fingerprint == "" || point.Config < 1 || point.Actor != s.cursorScope("recommendation:"+scope) {
		return rankCursor{}, command.ErrInvalid
	}
	return point, nil
}

// 所有候选以固定次序参与摘要。变更分值、排序、标题、分类或推荐标记后，旧页不能继续拼接。
func rankFingerprint(db *gorm.DB) (fingerprint string, err error) {
	err = db.Table("(?) AS ranked", rankProjection(rankQuery(db))).
		Select("md5(coalesce(jsonb_agg(to_jsonb(ranked) ORDER BY rank)::text, '[]'))").
		Scan(&fingerprint).Error
	return
}

// RecommendedIDsFromDB 使用调用方公开投影的同一快照读取榜单。
func (s *Service) RecommendedIDsFromDB(ctx context.Context, db *gorm.DB) ([]string, error) {
	db = db.WithContext(ctx)
	settings, err := readRecommendationSettings(db, false)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, settings.DisplayCount)
	err = rankQuery(db).Order(rankingOrder).Limit(settings.DisplayCount).Pluck("community_guides.id", &ids).Error
	return ids, err
}

// ListRecommendations 查询运营工作台的顺序与配置。
func (s *Service) ListRecommendations(ctx context.Context, token, cursor string, limit int) (out RecommendationPage, err error) {
	return s.SearchRecommendations(ctx, token, cursor, limit, RecommendationFilters{})
}

// SearchRecommendations 先按全量开始排名，再筛选本次工作台的候选。
func (s *Service) SearchRecommendations(ctx context.Context, token, cursor string, limit int, filters RecommendationFilters) (out RecommendationPage, err error) {
	filters, err = filters.normalized()
	if err != nil {
		return out, err
	}
	if limit < 1 || limit > 50 {
		return out, command.ErrInvalid
	}
	err = s.adminRead(ctx, token, "recommendation", adminauth.ManageGuideRecommendations, func(db *gorm.DB, actor command.Actor) error {
		settings, err := readRecommendationSettings(db, false)
		if err != nil {
			return err
		}
		out.DisplayCount, out.ConfigVersion = settings.DisplayCount, settings.Version
		scope := filters.cursorScope(actor.ID, "")
		var fingerprint string
		// 分栏、标题、分类和游标的过滤都放在全局窗口计算之外。
		q := db.Table("(?) AS ranked", rankProjection(rankQuery(db))).
			Select("ranked.*, (rank <= ?) AS on_home", settings.DisplayCount).
			Order("total_heat DESC, first_published_at DESC, id ASC")
		if filters.Keyword != "" {
			q = q.Where("strpos(lower(title), ?) > 0", filters.Keyword)
		}
		if filters.Category != "" {
			q = q.Where("category = ?", filters.Category)
		}
		switch filters.Scope {
		case "home":
			q = q.Where("rank <= ?", settings.DisplayCount)
		case "recommended":
			q = q.Where("recommended")
		case "available":
			q = q.Where("NOT recommended")
		}
		if cursor != "" {
			point, err := s.readRankCursor(cursor, scope)
			if err != nil {
				return err
			}
			if point.Config != settings.Version {
				return ErrRankChanged
			}
			fingerprint, err = rankFingerprint(db)
			if err != nil {
				return err
			}
			if point.Fingerprint != fingerprint {
				return ErrRankChanged
			}
			q = q.Where(`total_heat < ? OR (total_heat = ? AND
				(first_published_at < ? OR (first_published_at = ? AND id > ?::uuid)))`,
				point.Heat, point.Heat, point.At, point.At, point.ID)
		}
		out.Items = []RankedRecommendation{}
		if err := q.Limit(limit + 1).Scan(&out.Items).Error; err != nil {
			return err
		}
		if len(out.Items) > limit {
			if fingerprint == "" {
				fingerprint, err = rankFingerprint(db)
				if err != nil {
					return err
				}
			}
			out.Items = out.Items[:limit]
			last := out.Items[limit-1]
			out.NextCursor = s.rankCursor(rankCursor{
				Actor: scope, Heat: last.TotalHeat, At: last.FirstPublishedAt, ID: last.ID,
				Fingerprint: fingerprint, Config: settings.Version,
			})
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	return
}

// SetRecommendation 更新当前布尔状态。分数始终只包含一次固定加分。
func (s *Service) SetRecommendation(ctx context.Context, token, key, rid, id string, in RecommendationInput) (out RecommendationItem, err error) {
	if !validID(id) || in.Recommended == nil || in.ExpectedVersion < 1 {
		return out, command.ErrInvalid
	}
	err = s.execute(ctx, mutation{
		token: token, key: key, rid: rid, method: http.MethodPut, path: "/admin/guide-recommendations/" + id,
		kind: "recommendation.set", adminAccess: "recommendation", permission: adminauth.ManageGuideRecommendations,
		request: in,
		apply: func(tx *command.Tx) (string, error) {
			row, err := guideRow(tx.DB(), id, "", true, true)
			if err != nil {
				return "", err
			}
			if row.FirstPublishedAt == nil {
				return "", command.ErrNotFound
			}
			if _, err = governancePublishedAttempt(tx.DB(), row); err != nil {
				return "", err
			}
			if row.RecommendationVersion != in.ExpectedVersion {
				return "", command.ErrVersionConflict
			}
			if row.Recommended == *in.Recommended {
				return id, nil
			}
			before := row.Recommended
			row.Recommended, row.RecommendationVersion = *in.Recommended, row.RecommendationVersion+1
			if err := saveGuide(tx.DB(), row); err != nil {
				return "", err
			}
			return id, guideAudit(tx, "recommendation.set", id, "", before, row.Recommended)
		},
		resolve: func(tx *command.Tx, _ string) error {
			// 一条语句读取公开资格、已审标题和计分，避免在重放事务内拼接不同提交。
			return missing(recommendations(tx.DB(), false).
				Select(recommendationColumns).
				Where("community_guides.id=?", id).
				Take(&out).Error)
		},
	})
	return
}

// SaveRecommendationSettings 只改变首页条数，保留每篇攻略的推荐标志。
func (s *Service) SaveRecommendationSettings(ctx context.Context, token, key, rid string, in RecommendationSettingsInput) (out RecommendationSettings, err error) {
	if in.ExpectedVersion < 1 || in.DisplayCount < 1 || in.DisplayCount > 20 {
		return out, command.ErrInvalid
	}
	err = s.execute(ctx, mutation{
		token: token, key: key, rid: rid, method: http.MethodPut, path: "/admin/guide-recommendations",
		kind: "recommendation.settings", adminAccess: "recommendation", permission: adminauth.ManageGuideRecommendations,
		request: in,
		apply: func(tx *command.Tx) (string, error) {
			row, err := readRecommendationSettings(tx.DB(), true)
			if err != nil {
				return "", err
			}
			if row.Version != in.ExpectedVersion {
				return "", command.ErrVersionConflict
			}
			if row.DisplayCount == in.DisplayCount {
				return recommendationConfigRef, nil
			}
			before := row.DisplayCount
			row.Version, row.DisplayCount = row.Version+1, in.DisplayCount
			if err := tx.DB().Save(&row).Error; err != nil {
				return "", err
			}
			return recommendationConfigRef, guideAudit(tx, "recommendation.settings", recommendationConfigRef, "", before, row.DisplayCount)
		},
		resolve: func(tx *command.Tx, _ string) error {
			row, err := readRecommendationSettings(tx.DB(), false)
			if err == nil {
				out = RecommendationSettings{DisplayCount: row.DisplayCount, ConfigVersion: row.Version}
			}
			return err
		},
	})
	return
}
