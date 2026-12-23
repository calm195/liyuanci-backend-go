package privacy

import (
	"context"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

// taskBoxAffected 在锁计划、即时隐藏和清理时使用同一递归范围，兼顾反馈下的举报。
const taskBoxAffected = `WITH RECURSIVE affected(id) AS (
 SELECT id FROM public.task_box_entries WHERE author_id=? OR wish_id IN (SELECT id FROM public.wishes WHERE owner_id=?)
 UNION SELECT c.id FROM public.task_box_entries c JOIN affected a ON a.id=c.parent_id)
`

// activateWishComments 在注销受理时同步隐藏评论及系统引用，不等待异步清理。
func activateWishComments(ctx context.Context, db *gorm.DB, id string) error {
	db = db.WithContext(ctx)
	// 注销受理时隐藏本人及其任务下的所有引用，清理进程随后删除密文、附件和回执。
	if e := db.Exec(taskBoxAffected+` UPDATE public.task_box_entries SET status='removed',visible_from=NULL,version=version+1 WHERE id IN(SELECT id FROM affected)`, id, id).Error; e != nil {
		return e
	}
	var affected []entity.WishComment
	if e := db.Where(`author_id=? OR wish_id IN(SELECT id FROM public.wishes WHERE owner_id=?)
 OR root_comment_id IN(SELECT id FROM public.wish_comments WHERE author_id=?)
 OR reply_to_comment_id IN(SELECT id FROM public.wish_comments WHERE author_id=?)`, id, id, id, id).Find(&affected).Error; e != nil {
		return e
	}
	ids := []string{}
	for _, c := range affected {
		ids = append(ids, c.ID)
		if e := hold(db, "wish_comment", c.ID, c.ContentVersion+1); e != nil {
			return e
		}
	}
	if len(ids) > 0 {
		if e := db.Model(&entity.WishComment{}).Where("id IN ?", ids).Updates(map[string]any{"status": "cancelled", "version": gorm.Expr("version+1")}).Error; e != nil {
			return e
		}
		if e := db.Model(&entity.WishCommentVersion{}).Where("comment_id IN ?", ids).Updates(map[string]any{"public_body": nil, "public_identity": nil}).Error; e != nil {
			return e
		}
		if e := db.Exec("UPDATE public.moderation_tasks SET status='cancelled',version=version+1 WHERE status IN('pending','human_required','machine_passed') AND content_id IN(SELECT id FROM public.content_registry WHERE kind='wish_comment' AND entity_id IN ?)", ids).Error; e != nil {
			return e
		}
		if e := db.Exec("DELETE FROM public.notifications WHERE id IN(SELECT notification_id FROM public.content_comment_notices WHERE comment_id IN ?)", ids).Error; e != nil {
			return e
		}
	}
	return db.Where("account_id=?", id).Delete(&entity.ContentFavorite{}).Error
}

// wishCommentsPlan 将评论链的全部主体纳入注销锁计划，防止提交审核与注销交错。
func wishCommentsPlan(ctx context.Context, db *gorm.DB, id string) (p command.Discovery, err error) {
	var links []struct{ WishID, AuthorID, OwnerID string }
	if err = db.WithContext(ctx).Raw(taskBoxAffected+`SELECT DISTINCT b.wish_id,b.author_id,w.owner_id FROM public.task_box_entries b
 JOIN public.wishes w ON w.id=b.wish_id JOIN affected a ON a.id=b.id`, id, id).Scan(&links).Error; err != nil {
		return
	}
	for _, link := range links {
		p.Accounts = append(p.Accounts, link.OwnerID, link.AuthorID)
		p.Resources = append(p.Resources, command.Resource{Kind: command.Wish, ID: link.WishID})
	}
	var rows []entity.WishComment
	err = db.WithContext(ctx).Where(`author_id=? OR wish_id IN(SELECT id FROM public.wishes WHERE owner_id=?) OR root_comment_id IN(SELECT id FROM public.wish_comments WHERE author_id=?) OR reply_to_comment_id IN(SELECT id FROM public.wish_comments WHERE author_id=?)`, id, id, id, id).Find(&rows).Error
	if err != nil {
		return
	}
	for _, row := range rows {
		q, e := wish.DiscoverWishComment(ctx, db, row.WishID, row.ID, row.RootCommentID, row.ReplyToCommentID)
		if e != nil {
			return p, e
		}
		p = merge(p, q)
	}
	return
}
