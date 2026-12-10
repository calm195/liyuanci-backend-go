package entity

// ResourceSubmissionQR 保存资料广场当前投稿二维码。
type ResourceSubmissionQR struct {
	ID            string `gorm:"column:id;type:uuid;primaryKey;autoIncrement:false;comment:投稿入口的固定标识"`
	Version       int64  `gorm:"column:version;type:bigint;not null;comment:投稿二维码发布版本"`
	PNG           []byte `gorm:"column:png;type:bytea;comment:切换前的规范化PNG图片，保留供回退" json:"-"`
	ObjectKey     string `gorm:"column:object_key;not null;default:'';comment:私有COS二维码对象键" json:"-"`
	ObjectVersion string `gorm:"column:object_version;not null;default:'';comment:私有COS二维码对象完整性摘要" json:"-"`
}

// TableName 返回投稿二维码所在的业务表。
func (ResourceSubmissionQR) TableName() string { return "public.resource_submission_qr" }
