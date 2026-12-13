package entity

// AnonymousCodeWatermark 保存数据库完整恢复所需的匿名分配代次。
type AnonymousCodeWatermark struct {
	ID         int16 `gorm:"column:id;type:smallint;primaryKey;autoIncrement:false;comment:水位单例主键" json:"-"`
	Generation int64 `gorm:"column:generation;type:bigint;not null;comment:最近一次已提交分配的代次" json:"-"`
}

// TableName 返回显式 schema 与表名。
func (AnonymousCodeWatermark) TableName() string { return "public.anonymous_code_watermark" }
