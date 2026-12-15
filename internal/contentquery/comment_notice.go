package contentquery

import (
	"crypto/sha256"
	"strconv"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// NotifyRejectedComment 在终审事务内仅给作者发送站内通知。确定性主键以评论和内容版本去重，
// 即使重发、人工复核轮次变化或事务重试也不会重复通知。外部响应不提供原稿或目标引用。
func NotifyRejectedComment(db *gorm.DB, domain, author, id string, version int64) error {
	if author == "" || id == "" || version < 1 {
		return command.ErrInvalid
	}
	kind := domain + "_comment_rejected"
	key := uuid.NewHash(sha256.New(), uuid.NameSpaceOID, []byte(kind+"/"+id+"/"+strconv.FormatInt(version, 10)), 8)
	return db.Exec(`INSERT INTO public.notifications(id,recipient_id,type,target_ref)
 SELECT ?,id,?,? FROM public.accounts WHERE id=? AND lifecycle='active'
 ON CONFLICT(id) DO NOTHING`, key.String(), kind, id, author).Error
}
