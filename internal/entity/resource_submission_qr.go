package entity

// ResourceSubmissionQR 保存资料广场当前投稿二维码。
type ResourceSubmissionQR struct {
	ID      string `gorm:"column:id;type:uuid;primaryKey;autoIncrement:false;comment:投稿入口的固定标识"`
	Version int64  `gorm:"column:version;type:bigint;not null;comment:投稿二维码发布版本"`
	PNG     []byte `gorm:"column:png;type:bytea;not null;comment:当前规范化 PNG 图片" json:"-"`
}

// TableName 返回投稿二维码所在的业务表。
func (ResourceSubmissionQR) TableName() string { return "public.resource_submission_qr" }
