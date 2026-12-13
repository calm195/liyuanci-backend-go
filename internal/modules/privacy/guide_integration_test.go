package privacy

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/migration"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

// TestPostgresCommunityGuideErasure 验证注销后他人的回复仍有可读根楼。
func TestPostgresCommunityGuideErasure(t *testing.T) {
	dsn := testconfig.Value("resource_test_dsn")
	if dsn == "" {
		t.Skip("需显式隔离 PostgreSQL")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	open := func(value string) *gorm.DB {
		t.Helper()
		db, err := gorm.Open(postgres.New(postgres.Config{DSN: value, PreferSimpleProtocol: true}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			t.Fatal("隔离测试库连接失败")
		}
		pool, err := db.DB()
		must(err)
		t.Cleanup(func() { _ = pool.Close() })
		return db
	}
	parent := open(dsn)
	var base string
	must(parent.Raw("SELECT current_database()").Scan(&base).Error)
	if base != "liyuanci" && base != "whisper_test" {
		t.Fatal("仅允许显式隔离父库")
	}
	name := "guide_cleanup_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	child := strings.Replace(dsn, "dbname="+base+" ", "dbname="+name+" ", 1)
	if child == dsn {
		t.Fatal("缺少显式测试库名")
	}
	must(parent.Exec("CREATE DATABASE " + name).Error)
	t.Cleanup(func() { must(parent.Exec("DROP DATABASE " + name).Error) })
	db := open(child)
	ctx, log := context.Background(), zap.NewNop()
	must(migration.Run(ctx, db, log, "up"))
	must(testconfig.ApplyDatabaseRoles(ctx, db, log))
	cleaner := open(child + " options='-c role=liyuanci_privacy_maintenance'")
	owner, peer := uuid.NewString(), uuid.NewString()
	for _, id := range []string{owner, peer} {
		must(db.Create(&entity.Account{ID: id, Nickname: "合成注销测试", Verification: "verified"}).Error)
	}
	now := time.Now()
	makeGuide := func(id string) (guideID, attemptID string) {
		t.Helper()
		guideID, attemptID = uuid.NewString(), uuid.NewString()
		must(db.Create(&entity.CommunityGuide{
			ID: guideID, OwnerID: id, Title: "攻略", Body: "正文", Category: "life", ImageIDs: []string{}, Version: 1,
			PublicAttempt: &attemptID, FirstPublishedAt: &now, UpdatedAt: now, Status: "published", RecommendationVersion: 1,
		}).Error)
		must(db.Create(&entity.CommunityGuideAttempt{
			ID: attemptID, GuideID: guideID, Title: "攻略", Body: "正文", Category: "life", ImageIDs: []string{},
			Status: "approved", Version: 1, Revision: 1, SubmittedAt: now,
		}).Error)
		return
	}
	owned, ownedAttempt := makeGuide(owner)
	shared, _ := makeGuide(peer)
	root, reply, unrelated := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, comment := range []entity.CommunityGuideComment{
		{ID: root, GuideID: shared, AuthorID: &owner, Body: "应清除的根评论", Status: "approved", Version: 1, SubmittedAt: now, PublishedAt: &now},
		{ID: reply, GuideID: shared, AuthorID: &peer, RootID: &root, ReplyToCommentID: &root, Body: "他人回复", Status: "approved", Version: 1, SubmittedAt: now, PublishedAt: &now},
		{ID: unrelated, GuideID: shared, AuthorID: &owner, Body: "无回复根楼", Status: "approved", Version: 1, SubmittedAt: now, PublishedAt: &now},
	} {
		must(db.Create(&comment).Error)
	}
	must(db.Create(&entity.ContentFavorite{AccountID: peer, TargetKind: "guide", TargetID: owned, CreatedAt: now}).Error)
	must(db.Create(&entity.CommunityGuideLike{AccountID: owner, GuideID: shared, CreatedAt: now}).Error)
	must(db.Create(&entity.CommunityGuideImage{ID: uuid.NewString(), OwnerID: owner, Media: "image/png",
		Original: []byte{1}, Preview: []byte{2}, Thumbnail: []byte{3}, Status: "ready", CreatedAt: now}).Error)
	must(db.Exec("UPDATE public.accounts SET lifecycle='deleting' WHERE id=?", owner).Error)
	must(cleaner.Transaction(func(tx *gorm.DB) error { return cleanAccount(tx, owner) }))
	var placeholder, survivor entity.CommunityGuideComment
	must(db.Where("id=?", root).Take(&placeholder).Error)
	must(db.Where("id=?", reply).Take(&survivor).Error)
	if placeholder.AuthorID != nil || placeholder.Body != "" || placeholder.Status != "withdrawn" ||
		survivor.RootID == nil || *survivor.RootID != root || survivor.Body != "他人回复" {
		t.Fatalf("注销清理未保留独立公开的回复：%+v %+v", placeholder, survivor)
	}
	for _, check := range []struct{ table, where, id string }{
		{"public.accounts", "id=?", owner},
		{"public.community_guides", "id=?", owned},
		{"public.community_guide_attempts", "id=?", ownedAttempt},
		{"public.community_guide_comments", "id=?", unrelated},
		{"public.community_guide_images", "owner_id=?", owner},
		{"public.community_guide_likes", "account_id=?", owner},
		{"public.content_favorites", "target_kind='guide' AND target_id=?", owned},
	} {
		var count int64
		must(db.Table(check.table).Where(check.where, check.id).Count(&count).Error)
		if count != 0 {
			t.Fatalf("注销后仍有 %s 数据", check.table)
		}
	}
}
