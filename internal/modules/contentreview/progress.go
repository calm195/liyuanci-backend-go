package contentreview

import "time"

// DelayThreshold 审核等待超时提示与队列统计共用同一边界。
const DelayThreshold = 5 * time.Minute

// Progress 只投影可公开给本人的阶段。超过五分钟未完成检测时提示延迟，不更改审核结论。
func Progress(status string, createdAt, now time.Time, mediaPending, attention bool) string {
	switch status {
	case "human_required":
		return "human_required"
	case "pending":
		if attention || now.Sub(createdAt) >= DelayThreshold {
			return "delayed"
		}
		if mediaPending {
			return "media_pending"
		}
		return "processing"
	}
	return ""
}
