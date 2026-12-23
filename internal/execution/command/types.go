// Package command 提供项目共享的短事务业务执行协议：当前授权、跨域锁序和幂等回执。
// 稳定错误与资源白名单由多个模块及HTTP边界共同使用，保持兼容；具体业务状态变化由注入回调负责。
package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// 稳定错误供 HTTP/消费者边界映射，不包含数据库、令牌或个人信息。
// ErrContentViolation 表示本次提交的内容被内容安全服务明确拒绝。
var ErrContentViolation = errors.New("提交内容含违规信息")

// ErrContentReview 表示微信给出待复核结果，当前写入不能发布。
var ErrContentReview = errors.New("提交内容待复核")

// ErrWeChatVisitExpired 表示该用户在微信文本检测所需时间内未访问小程序。
var ErrWeChatVisitExpired = fmt.Errorf("微信用户最近访问记录已过期：%w", ErrUnavailable)

// ErrMediaReviewPending 表示微信已受理，当前保留原上传以查验结果。
var ErrMediaReviewPending = errors.New("图片正在审核")

// PublicImageCheck 校验当前预约对应的实际图片，只有明确通过才返回成功。
type PublicImageCheck func(context.Context, string, string, int, []byte) error

// PublicTextCheck 只为当前已授权主体检查待发布的完整文本字段。
type PublicTextCheck func(context.Context, *gorm.DB, string, int, []string) error

// LocatedRejection 是允许返回给调用方的业务码及其原始输入位置。
type LocatedRejection struct {
	Code          string `json:"error_code"`
	BlockIndex    *int   `json:"block_index,omitempty"`
	ImagePosition *int   `json:"image_position,omitempty"`
}

// Error 返回稳定的业务拒绝标识。
func (e *LocatedRejection) Error() string { return e.Code }

// Check 以事务中已经确认的账号绑定提交内容。
func (check PublicTextCheck) Check(ctx context.Context, tx *Tx, scene int, fields ...string) error {
	if check == nil {
		return nil
	}
	return check(ctx, tx.DB(), tx.Actor().ID, scene, fields)
}

// ForReview 保留微信复核结论供持久审核任务使用，明确违规和技术故障仍中止写入。
func (check PublicTextCheck) ForReview(ctx context.Context, tx *Tx, scene int, fields ...string) (bool, error) {
	err := check.Check(ctx, tx, scene, fields...)
	if errors.Is(err, ErrContentReview) {
		return true, nil
	}
	return false, err
}

var (
	// ErrVerificationRequired 表示当前操作需要已通过学生认证。
	ErrVerificationRequired = errors.New("需要学生认证")
	// ErrModeUnavailable 表示所选身份档位缺少当前受控资料。
	ErrModeUnavailable = errors.New("身份档位暂不可用")
	// ErrDictionaryChanged 表示客户端字典版本已经变更。
	ErrDictionaryChanged = errors.New("字典版本已变更")
	// ErrNicknameNotReady 表示指定昵称不是本人当前已批准版本。
	ErrNicknameNotReady = errors.New("昵称尚未就绪")
	// ErrInvalid 表示请求或服务端策略无效。
	ErrInvalid = errors.New("命令输入无效")
	// ErrUnauthenticated 表示当前会话不可使用。
	ErrUnauthenticated = errors.New("会话无效")
	// ErrForbidden 表示当前权限不足。
	ErrForbidden = errors.New("当前权限不允许")
	// ErrNotFound 表示目标或结果不可访问。
	ErrNotFound = errors.New("目标不存在")
	// ErrVersionConflict 表示客户端版本已过期。
	ErrVersionConflict = errors.New("版本冲突")
	// ErrIdempotencyConflict 表示同一键关联不同请求。
	ErrIdempotencyConflict = errors.New("幂等键与请求不一致")
	// ErrAssetNotReady 表示本人资源仍在处理或未通过安全检查。
	ErrAssetNotReady = errors.New("资源尚未就绪")
	// ErrClientUpgradeRequired 表示旧匿名关系协议已经永久退出。
	ErrClientUpgradeRequired = errors.New("客户端需要升级")
	// ErrConflict 表示数据库业务约束冲突。
	ErrConflict = errors.New("业务约束冲突")
	// ErrTaskBoxAlreadyCreated 表示本账号在同一期已有在用任务盒。
	ErrTaskBoxAlreadyCreated = errors.New("本期已有任务盒，请返回原稿或查看本人进度")
	// ErrTaskBoxCardLimit 表示当前投递人在本心愿的两个位置已被占用。
	ErrTaskBoxCardLimit = errors.New("本盒已投满两张")
	// ErrTaskBoxAlreadyEnabled 表示已有其他任务盒活动占用启用名额。
	ErrTaskBoxAlreadyEnabled = errors.New("已有一期任务盒启用，请先关闭该期活动")
	// ErrCapsuleLimit 表示本人未终结胶囊达到活动额度。
	ErrCapsuleLimit = errors.New("活动胶囊已达上限")
	// ErrActiveWishLimit 表示保留匹配的回退将超过活跃心愿额度。
	ErrActiveWishLimit = errors.New("活跃心愿额度已满")
	// ErrDuplicateApplication 表示同人同心愿已有未终结申请。
	ErrDuplicateApplication = errors.New("已有未终结申请")
	// ErrWarningWait 表示警告尚未达到服务器确认时刻。
	ErrWarningWait = errors.New("警告展示时间不足")
	// ErrBlockedInteraction 表示双方当前存在拉黑限制。
	ErrBlockedInteraction = errors.New("当前不可交互")
	// ErrReviewPending 表示申请尚未获准生效。
	ErrReviewPending = errors.New("申请仍待审核")
	// ErrRetry 表示并发状态变化且达到上限后可再次请求。
	ErrRetry = errors.New("并发状态变化，请重试")
	// ErrUnavailable 表示数据库操作无法安全完成。
	ErrUnavailable = errors.New("命令存储不可用")
	// ErrPreparationRequired 从尚无回执的事务返回，由调用方在锁外准备外部资源。
	ErrPreparationRequired = errors.New("命令需要外部准备")
	// ErrBannerUploadAssetChanged 表示上传已受理，目录随后发生变化。
	ErrBannerUploadAssetChanged = errors.New("原上传已受理，素材已更新，请重新选择")
	// ErrBannerUploadAssetRemoved 表示上传已受理，素材后来被移除。
	ErrBannerUploadAssetRemoved = errors.New("原上传已受理，素材已删除")
	// ErrBannerUploadRecheckRequired 表示回执存在，无法核实原图版本。
	ErrBannerUploadRecheckRequired = errors.New("请在素材库核对原上传结果")
	// ErrBannerUploadNotCommitted 表示上传在事务提交前终止。
	ErrBannerUploadNotCommitted = errors.New("本次图片上传未写入")
	// ErrBannerImageInvalid 表示指定图片已确定无法使用。
	ErrBannerImageInvalid = errors.New("图片已失效，请重新选择")
	// ErrBannerImageUnavailable 表示暂时无法核实图片。
	ErrBannerImageUnavailable = errors.New("暂时无法读取图片，请重试")
	// ErrInternal 表示回调失败或违反事务契约。
	ErrInternal = errors.New("命令执行失败")
)

// Config 由装配方显式确定技术超时、重试上限和回执保留期，不隐含生产参数。
type Config struct {
	Timeout     time.Duration
	LockTimeout time.Duration
	ReceiptTTL  time.Duration
	MaxAttempts int
}

// Access 是服务端路由固定的学生权限要求；Restricted 仅用于申诉、警告和隐私等限定入口。
type Access string

const (
	// Restricted 只要求有效会话与存续主体，允许受罚账号走限定操作。
	Restricted Access = "restricted"
	// Ordinary 拒绝当前禁言或封禁，不强求学生资格已通过。
	Ordinary Access = "ordinary"
	// Verified 额外要求当前学生资格通过。
	Verified Access = "verified"
)

// ResourceKind 对应固定白名单及锁序，不接收客户端表名。
type ResourceKind string

const (
	// MatchmakingActivity 串行化同活动报名、配对和任务发布。
	MatchmakingActivity ResourceKind = "matchmaking_activity"

	// MatchmakingTrait 串行化特质审核及选用投影。
	MatchmakingTrait ResourceKind = "matchmaking_trait"
	// ResourceCategory 在资料之前锁定分类。
	ResourceCategory ResourceKind = "resource_category"
	// ResourceMaterial 在分类后锁定资料并串行反馈。
	ResourceMaterial ResourceKind = "resource_material"
	// Asset 是账号之后、互动资源之前锁定的私有学生卡。
	Asset ResourceKind = "asset"
	// IdentityReview 在学生卡之后锁定人工认证申请。
	IdentityReview ResourceKind = "identity_review"
	// Account 使用已经取得的账号 guard，不作为普通资源重复锁定。
	Account ResourceKind = "account"
	// Wish 在申请和会话前锁定。
	Wish ResourceKind = "wish"
	// Guide 使用稳定攻略标识串行化公开资格与互动写入。
	Guide ResourceKind = "guide"
	// WishComment 在心愿之后、审核任务之前锁定心愿评论。
	WishComment ResourceKind = "wish_comment"
	// Application 在心愿后锁定。
	Application ResourceKind = "application"
	// Match 在申请后锁定。
	Match ResourceKind = "match"
	// Conversation 在匹配后锁定。
	Conversation ResourceKind = "conversation"
	// WhisperPost 在审核任务前锁定树洞父帖。
	WhisperPost ResourceKind = "whisper_post"
	// WhisperNickname 以随机内容注册标识锁定昵称版本，不使用账号标识冒充内容标识。
	WhisperNickname ResourceKind = "whisper_nickname"
	// WhisperCapsule 在审核任务前锁定私人胶囊。
	WhisperCapsule ResourceKind = "whisper_capsule"
	// WhisperComment 在父帖后、审核任务前锁定暖评。
	WhisperComment ResourceKind = "whisper_comment"
	// ModerationTask 在普通业务资源后锁定，expected_version绑定案件独立版本。
	ModerationTask ResourceKind = "moderation_task"
	// Message 在审核任务后锁定。
	Message ResourceKind = "message"
	// Penalty 是账号之后的处罚资源。
	Penalty ResourceKind = "penalty"
	// Report 是精确举报案件资源。
	Report ResourceKind = "report"
	// Appeal 是处罚申诉资源。
	Appeal ResourceKind = "appeal"
	// CrisisCase 在普通业务资源之后锁定危机案件。
	CrisisCase ResourceKind = "crisis_case"
	// EvidenceCase 在危机案件之后锁定证据范围。
	EvidenceCase ResourceKind = "evidence_case"
	// Notification 在消息之后锁定通知。
	Notification ResourceKind = "notification"
	// Feedback 在账号之后锁定原反馈及运营处理版本。
	Feedback ResourceKind = "feedback"
)

// Resource 是需要按层级和 UUID 锁定的技术引用。
type Resource struct {
	Kind ResourceKind
	ID   string
}

// Expectation 将并发协议字段绑定到明确对象，禁止混用评论代次、会话代次和资源版本。
type Expectation struct {
	Name   string
	Target Resource
	Value  int64
}

// Discovery 是只读发现的完整参与集合，任一集合变化均回滚后重新发现。
type Discovery struct {
	Accounts  []string
	Admins    []string
	Resources []Resource
}

// Subject 是数据库会话解析出的主体引用，不接受客户端自行指定的身份。
type Subject struct {
	Kind string
	ID   string
}

// Actor 是持锁后从数据库读取的当前主体及后台角色。
type Actor struct {
	Subject
	AuthEpoch int64
	Roles     []string
}

// Input 保存临时请求输入；Request 须为处理器已验证的类型化 DTO，不持久化原文。
type Input struct {
	Token          string
	IdempotencyKey string
	RequestID      string
	Request        any
	Expectations   []Expectation
}

// Definition 只能由可信服务端装配，不能从请求反序列化策略或回调。
// ResourcePath 是已解析目标的规范资源路径，不含 query/fragment；回执按方法和该路径隔离。
// Discover 必须只读；Authorize 校验当前资格/对象访问，不能把首次业务状态当重放授权。
// Apply 仅执行本事务数据库操作，无外部发送；Resolve 重查当前结果可访问性，不回放正文。
type Definition struct {
	// PreserveStudentVerificationOnReplay 保留既有认证级回执保护，策略放行的未认证原请求仍可安全查结果。
	PreserveStudentVerificationOnReplay bool
	// RetainReceipt 将最小回执保留至业务生命周期结束，技术期限不再允许重建命令。
	RetainReceipt bool
	// RetainLegacyReceipt 让已改为长期保留的路由也识别迁移前写入的普通回执。
	RetainLegacyReceipt bool
	// IdentityLock 在主体锁之前串行化身份绑定与检索密钥轮换。
	IdentityLock bool
	Kind         string
	Method       string
	ResourcePath string
	ActorKind    string
	Access       Access
	AllowedRoles []string
	// AdminPermission 在主体锁内复核独立运营授权，供无需旧岗位的管理命令使用。
	AdminPermission func(context.Context, *Tx) error
	// RequiredExpectations 由路由声明必填并发字段，防止更新入口遗漏客户端版本。
	RequiredExpectations []string
	Discover             func(context.Context, *gorm.DB, Subject) (Discovery, error)
	Authorize            func(context.Context, *Tx) error
	// PersistIntent 仅供不可撤销删除：在授权、版本及幂等复核后，先提交独立恢复日志。
	// 此回调禁止业务写入或外部发送；成功后即使本库事务失败也必须由恢复消费者继续删除。
	PersistIntent func(context.Context, *Tx) error
	Apply         func(context.Context, *Tx) (string, error)
	Resolve       func(context.Context, *Tx, string) error
}

// Outcome 只返回技术结果引用，不保留历史状态或正文投影。
type Outcome struct {
	Ref      string
	Replayed bool
	Attempts int
}

// Guard 是持锁账号的当前状态。
type Guard struct {
	ID           string
	Lifecycle    string
	Verification string
	AuthEpoch    int64
	Version      int64
}

// Snapshot 是已锁资源的版本元数据；零版本表示该表尚无通用版本字段，不可用作版本断言。
type Snapshot struct {
	Resource
	Version    int64
	WriteEpoch int64
	// CommentsEpoch 仅来自树洞父帖，不能用会话写代次替代。
	CommentsEpoch int64
}

// Tx 的生命周期由 Engine 独占；不得保存到回调之外、手动提交/回滚或建立独立写事务。
type Tx struct {
	db               *gorm.DB
	actor            Actor
	now              time.Time
	guards           map[string]Guard
	resources        map[Resource]Snapshot
	resultVersionRef *string
	resultVersion    *int64
}

// SetResultVersion 将不可变引用和提交版号与命令回执一起保存。
func (t *Tx) SetResultVersion(ref string, version int64) error {
	if !uuid(ref) || version < 1 {
		return ErrInvalid
	}
	t.resultVersionRef, t.resultVersion = &ref, &version
	return nil
}

// ResultVersion 返回当前命令的提交版号和不可变引用。历史回执没有这些字段。
func (t *Tx) ResultVersion() (ref string, version int64, present bool) {
	if t.resultVersionRef != nil {
		ref = *t.resultVersionRef
	}
	if t.resultVersion != nil {
		version = *t.resultVersion
	}
	return ref, version, t.resultVersionRef != nil || t.resultVersion != nil
}

// DB 供 repository 使用当前事务，不能 Commit/Rollback 或关闭连接池。
func (t *Tx) DB() *gorm.DB { return t.db }

// Actor 返回当前授权主体的副本，修改返回值不会改变框架授权状态。
func (t *Tx) Actor() Actor {
	result := t.actor
	result.Roles = append([]string(nil), result.Roles...)
	return result
}

// Now 是取得全部锁后读取的数据库时间，本事务的业务期限判断复用该时间。
func (t *Tx) Now() time.Time { return t.now }

// Guard 返回已锁账号快照。
func (t *Tx) Guard(id string) (Guard, bool) {

	got, ok := t.guards[id]
	return got, ok
}

// Resource 返回已锁资源版本。
func (t *Tx) Resource(ref Resource) (Snapshot, bool) {

	got, ok := t.resources[ref]
	return got, ok
}
