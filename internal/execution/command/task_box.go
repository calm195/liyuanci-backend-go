package command

import "context"

type taskBoxReadKey struct{}

// WithTaskBoxReadV2 仅在读取入口验证两项版本声明后使用。
func WithTaskBoxReadV2(ctx context.Context) context.Context {
	return context.WithValue(ctx, taskBoxReadKey{}, true)
}

// TaskBoxReadV2 读取能力独立于原协议和写入权限。
func TaskBoxReadV2(ctx context.Context) bool {
	return TaskBoxSupported(ctx) && ctx.Value(taskBoxReadKey{}) == true
}

// TaskBoxPrivatePaused 不影响本人回执、核实和撤回。
func TaskBoxPrivatePaused(ctx context.Context) bool {
	return TaskBoxReadsPaused(ctx) || taskBoxPauses(ctx).PausePrivateReads
}

// TaskBoxPreviewsPaused 暂停预告时继续按原时刻开盒。
func TaskBoxPreviewsPaused(ctx context.Context) bool {
	return TaskBoxReadsPaused(ctx) || taskBoxPauses(ctx).PausePreviews
}

type taskBoxCapabilityKey struct{}
type taskBoxPausesKey struct{}

// TaskBoxPauses 保存服务启动时读取的应急暂停配置，不由请求头决定。
type TaskBoxPauses struct {
	PauseReads, PauseWrites, PauseTasks, PauseFeedback, PauseNotices  bool
	PauseOwners, PausePrivateReads, PausePrivateWrites, PausePreviews bool
}

// WithTaskBoxPauses 注入部署级开关，正常活动启停不影响该值。
func WithTaskBoxPauses(ctx context.Context, pauses TaskBoxPauses) context.Context {
	return context.WithValue(ctx, taskBoxPausesKey{}, pauses)
}

func taskBoxPauses(ctx context.Context) TaskBoxPauses {
	p, _ := ctx.Value(taskBoxPausesKey{}).(TaskBoxPauses)
	return p
}

// TaskBoxReadsPaused 同时隔离专属读取、图片和混合分页，不修改原开盒时刻。
func TaskBoxReadsPaused(ctx context.Context) bool {
	return taskBoxPauses(ctx).PauseReads
}

// TaskBoxWritesPaused 暂停新增内容。核实、撤回、举报和运营处置不属于新增内容。
// 读取暂停时无法核验涉及公开内容的操作，专属路径整体拒绝，防止绕过隔离。
func TaskBoxWritesPaused(ctx context.Context, op string) bool {
	p := taskBoxPauses(ctx)
	if p.PauseReads {
		return true
	}
	switch op {
	case "owner":
		return p.PauseWrites || p.PauseOwners
	case "private_edit":
		return p.PauseWrites || p.PauseTasks || p.PausePrivateWrites || p.PausePrivateReads
	case "task", "edit":
		return p.PauseWrites || p.PauseTasks
	case "feedback", "image":
		return p.PauseWrites || p.PauseFeedback
	case "wish", "reply", "comment":
		return p.PauseWrites
	default:
		return false
	}
}

// WithTaskBoxCapability 由入口记录客户端能否处理任务盒投影，在分页前统一过滤旧端不识别的记录。
func WithTaskBoxCapability(ctx context.Context, enabled bool) context.Context {
	return context.WithValue(ctx, taskBoxCapabilityKey{}, enabled)
}

// TaskBoxSupported 仅在服务读取开放且端支持协议时输出新投影，不能代替用户授权。
func TaskBoxSupported(ctx context.Context) bool {
	return ctx.Value(taskBoxCapabilityKey{}) == true && !TaskBoxReadsPaused(ctx)
}
