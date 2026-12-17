package privacy

import "context"

// Intent 只包含恢复删除必需的随机引用，不复制身份、正文或管理员理由。
type Intent struct {
	// initial 仅在新受理时使用，独立加密保管，不在意图或恢复分页中复制对象键。
	initial *objectManifest
	// confirmedManifest 只来自 AllIntents 当前页，供恢复核验使用，不进入意图密文。
	confirmedManifest string
	// OnlineCleanup 是随恢复意图保存的完成口径，历史意图缺省为旧版。
	OnlineCleanup bool `json:"online_cleanup,omitempty"`
	// ReceiptDeadline 记录受理时的匿名回执绝对期限，单位毫秒，恢复时不延长。
	ReceiptDeadline int64 `json:"receipt_deadline,omitempty"`
	// SourceModule 随持久意图恢复投影命名空间，历史空值按旧入口处理。
	SourceModule string `json:"source_module,omitempty"`
	ID           string `json:"id"`
	Scope        string `json:"scope"`
	Target       string `json:"target"`
}

// Journal 必须使用独立于业务恢复的持久资源；Append成功即授权恢复程序继续删除。
// Pending不得漏过未确认意图，Confirm只在数据库清理事务提交后调用。
type Journal interface {
	Append(context.Context, Intent) error
	Pending(context.Context, string, int) ([]Intent, error)
	Confirm(context.Context, string) error
}
