package entity

// WhisperVersionImage 保存帖子精确版本中的有序图片引用。
type WhisperVersionImage struct {
	PostID         string `gorm:"column:post_id;type:uuid;primaryKey;autoIncrement:false;comment:所属帖子" json:"-"`
	ContentVersion int64  `gorm:"column:content_version;primaryKey;autoIncrement:false;comment:所属精确正文版本" json:"-"`
	ImageID        string `gorm:"column:image_id;type:uuid;primaryKey;autoIncrement:false;comment:已检测的本人图片" json:"-"`
	Position       int16  `gorm:"column:position;not null;comment:展示顺序，零至二" json:"-"`
}

// TableName 返回图片关联表。
func (WhisperVersionImage) TableName() string { return "public.whisper_version_images" }
