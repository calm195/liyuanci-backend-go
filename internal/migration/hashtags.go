package migration

import (
	"context"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
)

// BackfillHashtags 分批处理迁移登记的存量候选。先锁所属内容再核对公开版本，与发布及撤回保持相同锁顺序。
func BackfillHashtags(ctx context.Context, db *gorm.DB, log *zap.Logger) (err error) {
	start := time.Now()
	total := 0
	defer func() {
		result := "success"
		if err != nil {
			result = "failure"
		}
		log.Info("公开标签回填完成", zap.String("result", result), zap.Int("checked", total), zap.Duration("duration", time.Since(start)))
	}()
	for {
		batch := 0
		err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var rows []entity.ContentHashtagBackfill
			if e := tx.Order("family,target_id").Limit(32).Find(&rows).Error; e != nil {
				return e
			}
			for _, row := range rows {
				table := "public.wishes"
				if row.Family == "whisper" {
					table = "public.whisper_posts"
				}
				// 若期间已撤回或删除，再读取只会清理旧候选；重复运行不重新发布内容。
				var ids []string
				if e := tx.Table(table).Select("id").Where("id=?", row.TargetID).Clauses(clause.Locking{Strength: "UPDATE"}).Find(&ids).Error; e != nil {
					return e
				}
				if e := tx.Exec("SELECT public.refresh_content_hashtags(?,?::uuid)", row.Family, row.TargetID).Error; e != nil {
					return e
				}
			}
			batch = len(rows)
			return nil
		})
		if err != nil || batch == 0 {
			return err
		}
		total += batch
	}
}
