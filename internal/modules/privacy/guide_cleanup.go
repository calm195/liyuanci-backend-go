package privacy

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
)

// collectGuideRefs 保留清理时需移除的审核、稿件和评论回执引用。
func collectGuideRefs(db *gorm.DB, account string) ([]string, error) {
	ownerGuides := db.Model(&entity.CommunityGuide{}).Select("id").Where("owner_id=?", account)
	var refs []string
	queries := []*gorm.DB{
		ownerGuides.Session(&gorm.Session{}),
		db.Model(&entity.CommunityGuideAttempt{}).Where("guide_id IN (?)", ownerGuides),
		db.Model(&entity.CommunityGuideImage{}).Where("owner_id=?", account),
		db.Model(&entity.CommunityGuideComment{}).Where("author_id=? OR guide_id IN (?)", account, ownerGuides),
	}
	for _, query := range queries {
		var ids []string
		if err := query.Pluck("id", &ids).Error; err != nil {
			return nil, err
		}
		refs = append(refs, ids...)
	}
	return refs, nil
}

// cleanGuides 清理本人攻略、配图和互动。其他账号仍有回复时保留不含个人信息的根楼。
func cleanGuides(db *gorm.DB, account string) error {
	// 按稳定 ID 锁住受影响的攻略，与互动更新、发布审核及运营治理串行。
	var locked []string
	err := db.Model(&entity.CommunityGuide{}).Where(`
		owner_id=?
		OR EXISTS (SELECT 1 FROM public.community_guide_comments c WHERE c.guide_id=community_guides.id AND c.author_id=?)
		OR EXISTS (SELECT 1 FROM public.community_guide_likes l WHERE l.guide_id=community_guides.id AND l.account_id=?)
		OR EXISTS (SELECT 1 FROM public.content_favorites f WHERE f.target_kind='guide' AND f.target_id=community_guides.id AND f.account_id=?)
	`, account, account, account, account).Clauses(clause.Locking{Strength: "UPDATE"}).Order("id").Pluck("id", &locked).Error
	if err != nil {
		return err
	}
	if err := db.Exec(`
		UPDATE public.community_guide_comments AS root SET
		    author_id=NULL, status='withdrawn', body='', reason='', decided_by=NULL,
		    hidden=false, version=root.version+1
		WHERE root.author_id=? AND root.root_id IS NULL AND root.published_at IS NOT NULL
		AND EXISTS (SELECT 1 FROM public.community_guides g WHERE g.id=root.guide_id AND g.owner_id<>?)
		AND EXISTS (
		    SELECT 1 FROM public.community_guide_comments r
		    JOIN public.accounts a ON a.id=r.author_id AND a.lifecycle='active'
		    WHERE r.guide_id=root.guide_id AND r.root_id=root.id AND r.author_id<>?
		    AND r.status IN ('approved','pending')
		)
	`, account, account, account).Error; err != nil {
		return err
	}
	if err := deleteRows(db, &entity.CommunityGuideComment{}, "author_id=?", account); err != nil {
		return err
	}
	if err := deleteRows(db, &entity.CommunityGuideLike{}, "account_id=?", account); err != nil {
		return err
	}
	if err := deleteRows(db, &entity.ContentFavorite{}, "target_kind='guide' AND target_id IN (SELECT id FROM public.community_guides WHERE owner_id=?)", account); err != nil {
		return err
	}
	if err := deleteRows(db, &entity.CommunityGuide{}, "owner_id=?", account); err != nil {
		return err
	}
	return deleteRows(db, &entity.CommunityGuideImage{}, "owner_id=?", account)
}
