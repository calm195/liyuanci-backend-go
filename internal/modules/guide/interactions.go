package guide

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// Metrics 反映当前有效互动、七天窗口热度以及读者本人的选择。
type Metrics struct {
	LikeCount           int64 `json:"like_count"`
	FavoriteCount       int64 `json:"favorite_count"`
	CommentCount        int64 `json:"comment_count"`
	InteractionHeat     int64 `json:"interaction_heat"`
	RecommendationBonus int64 `json:"recommendation_bonus"`
	TotalHeat           int64 `json:"total_heat"`
	Liked               bool  `json:"liked"`
	Favorited           bool  `json:"favorited"`
}

// 热度在同一语句时刻统计当前有效的点赞、收藏和公开评论。
const heatJoins = `
	CROSS JOIN (SELECT statement_timestamp() AS at) AS score_clock
	CROSS JOIN LATERAL (
		SELECT count(*) AS count,
			count(*) FILTER (WHERE l.created_at > score_clock.at - INTERVAL '7 days' AND l.created_at <= score_clock.at) AS heat
		FROM public.community_guide_likes l
		JOIN public.accounts a ON a.id=l.account_id AND a.lifecycle='active'
		WHERE l.guide_id=community_guides.id
	) AS likes
	CROSS JOIN LATERAL (
		SELECT count(*) AS count,
			count(*) FILTER (WHERE f.created_at > score_clock.at - INTERVAL '7 days' AND f.created_at <= score_clock.at) AS heat
		FROM public.content_favorites f
		JOIN public.accounts a ON a.id=f.account_id AND a.lifecycle='active'
		WHERE f.target_kind='guide' AND f.target_id=community_guides.id
	) AS favorites
	CROSS JOIN LATERAL (
		SELECT count(*) AS count,
			count(*) FILTER (WHERE c.published_at > score_clock.at - INTERVAL '7 days' AND c.published_at <= score_clock.at) AS heat
		FROM public.community_guide_comments c
		JOIN public.accounts a ON a.id=c.author_id AND a.lifecycle='active'
		WHERE c.guide_id=community_guides.id AND c.status='approved' AND NOT c.hidden AND c.published_at IS NOT NULL
	) AS comments`

const interactionHeatSQL = "(likes.heat + favorites.heat + comments.heat)"
const bonusSQL = "CASE WHEN community_guides.recommended THEN 100 ELSE 0 END"
const totalHeatSQL = "(" + interactionHeatSQL + " + " + bonusSQL + ")"

// Metrics 由当前有效记录计算。取消、下架及窗口到期后的读取立即反映变化。
func (s *Service) Metrics(ctx context.Context, db *gorm.DB, guideID, readerID string) (Metrics, error) {
	return s.metrics(ctx, db, guideID, readerID, false)
}

func scoreJoins(snapshot bool) string {
	if snapshot {
		return strings.Replace(heatJoins, "statement_timestamp()", "transaction_timestamp()", 1)
	}
	return heatJoins
}

func (s *Service) metrics(ctx context.Context, db *gorm.DB, guideID, readerID string, snapshot bool) (Metrics, error) {
	if db == nil {
		db = s.db
	}
	var out Metrics
	q := liveGuides(db.WithContext(ctx)).
		Select(`likes.count AS like_count, favorites.count AS favorite_count, comments.count AS comment_count,
			`+interactionHeatSQL+` AS interaction_heat, `+bonusSQL+` AS recommendation_bonus, `+totalHeatSQL+` AS total_heat,
			EXISTS (SELECT 1 FROM public.community_guide_likes l WHERE l.guide_id=community_guides.id AND l.account_id=NULLIF(?,'')::uuid) AS liked,
			EXISTS (SELECT 1 FROM public.content_favorites f WHERE f.target_kind='guide' AND f.target_id=community_guides.id AND f.account_id=NULLIF(?,'')::uuid) AS favorited`, readerID, readerID).
		Joins(scoreJoins(snapshot)).
		Where("community_guides.id=?", guideID)
	err := missing(q.Take(&out).Error)
	return out, err
}

// SetLike 将点赞与状态变化串行化，防止重复操作刷新生效时刻。
func (s *Service) SetLike(ctx context.Context, token, key, rid, id string, active bool) (out Metrics, err error) {
	if !validID(id) {
		return out, command.ErrInvalid
	}
	method := http.MethodDelete
	if active {
		method = http.MethodPut
	}
	err = s.execute(ctx, mutation{
		token: token, key: key, rid: rid, method: method,
		path: fmt.Sprintf("/guides/%s/likes/me", id), kind: "like.set", request: active,
		authorize: func(tx *command.Tx) error {
			_, err := guideRow(tx.DB(), id, "", true, true)
			return err
		},
		apply: func(tx *command.Tx) (string, error) {
			actor := tx.Actor().ID
			if active {
				row := entity.CommunityGuideLike{GuideID: id, AccountID: actor, CreatedAt: tx.Now()}
				return id, tx.DB().Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error
			}
			return id, tx.DB().Where("guide_id=? AND account_id=?", id, actor).Delete(&entity.CommunityGuideLike{}).Error
		},
		resolve: func(tx *command.Tx, _ string) error {
			var err error
			out, err = s.Metrics(ctx, tx.DB(), id, tx.Actor().ID)
			return err
		},
	})
	return
}

// ReadInteractionSummary 查询收藏可用的当前公开攻略快照。
func ReadInteractionSummary(ctx context.Context, db *gorm.DB, id string) (title, excerpt string, err error) {
	if !validID(id) {
		return "", "", command.ErrNotFound
	}
	var row entity.CommunityGuideAttempt
	err = liveGuides(db.WithContext(ctx)).
		Joins("JOIN public.community_guide_attempts v ON v.id=community_guides.public_attempt AND v.guide_id=community_guides.id AND v.status='approved'").
		Where("community_guides.id=? AND NOT community_guides.hidden", id).
		Select("v.title,v.body,v.image_ids").Take(&row).Error
	if err != nil {
		return "", "", missing(err)
	}
	doc, err := parseGuideBody(row.Body, row.ImageIDs)
	return row.Title, doc.excerpt, err
}
