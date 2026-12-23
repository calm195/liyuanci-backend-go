package gateway

import (
	"context"
	"encoding/json"
	"net/url"
	"time"

	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// CheckPublicText 调用微信文本内容安全 v2，只向业务层传递有限的结果。
func (w *WeChat) CheckPublicText(ctx context.Context, openID string, scene int, content string) (err error) {
	start := time.Now()
	stage := "input"
	var providerCode *int
	defer func() {
		result := "pass"
		if err != nil {
			result = err.Error()
		}
		fields := []zap.Field{zap.Int("scene", scene), zap.Duration("duration", time.Since(start)), zap.String("result", result), zap.String("stage", stage)}
		if providerCode != nil {
			fields = append(fields, zap.Int("provider_code", *providerCode))
		}
		w.logger.Info("微信文本安全检测完成", fields...)
	}()
	if openID == "" || scene < 1 || scene > 4 || content == "" {
		return command.ErrUnavailable
	}
	for range 2 {
		stage, providerCode = "token", nil
		token, err := w.codeToken(ctx)
		if err != nil {
			return command.ErrUnavailable
		}
		query := url.Values{"access_token": {token}}
		stage = "request"
		body, err := w.wechatPost(ctx, wechatAPI+"/wxa/msg_sec_check?"+query.Encode(), map[string]any{
			"version": 2, "openid": openID, "scene": scene, "content": content,
		}, 32<<10)
		if err != nil {
			return command.ErrUnavailable
		}
		stage = "response"
		rejected, code, err := parseWeChatTextResult(body)
		providerCode = code
		clear(body)
		if !rejected {
			return err
		}
		w.codeTokens.mu.Lock()
		if w.codeTokens.value == token {
			w.codeTokens.expiresAt = time.Time{}
		}
		w.codeTokens.mu.Unlock()
	}
	return command.ErrUnavailable
}

// parseWeChatTextResult 区分凭据过期、明确违规、待复核以及不可用。
func parseWeChatTextResult(body []byte) (refresh bool, providerCode *int, err error) {
	fields, err := wechatFields(body)
	var code *int
	if err != nil || json.Unmarshal(fields["errcode"], &code) != nil || code == nil {
		return false, nil, command.ErrUnavailable
	}
	switch *code {
	case 40001, 40014, 42001:
		return true, code, command.ErrUnavailable
	case 61010:
		return false, code, command.ErrWeChatVisitExpired
	case 87014:
		return false, code, command.ErrContentViolation
	case 0:
	default:
		return false, code, command.ErrUnavailable
	}
	var result struct {
		Suggest string `json:"suggest"`
	}
	if json.Unmarshal(fields["result"], &result) != nil {
		return false, code, command.ErrUnavailable
	}
	switch result.Suggest {
	case "pass":
		return false, code, nil
	case "review":
		return false, code, command.ErrContentReview
	case "risky":
		return false, code, command.ErrContentViolation
	default:
		return false, code, command.ErrUnavailable
	}
}
