package entity

// CommentSeal 保存不可再次执行的本人评论请求摘要，不保留正文。
type CommentSeal struct {
	ActorID     string `gorm:"type:uuid;primaryKey;comment:发言账号"`
	CommandKind string `gorm:"primaryKey;comment:命令作用域"`
	KeyHash     []byte `gorm:"primaryKey;comment:幂等键摘要"`
	RequestHash []byte `gorm:"not null;comment:请求内容摘要"`
}

// TableName 固定封闭记录的业务表。
func (CommentSeal) TableName() string { return "public.comment_seals" }
