package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/gateway"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// TestGuideLongTextChunks 验证最大长度攻略完整送检，且末段依赖异常覆盖此前的复核结论。
func TestGuideLongTextChunks(t *testing.T) {
	const tail = "末处说明"
	text := []rune("攻略标题\n" + strings.Repeat("字", 12000-len([]rune(tail))) + tail)
	for _, failTail := range []bool{false, true} {
		deadline := time.Now().Add(time.Minute)
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		var chunks []string
		client := &http.Client{Timeout: 2 * time.Minute, Transport: guideTextTransport(func(req *http.Request) (*http.Response, error) {
			if budget, ok := req.Context().Deadline(); !ok || !budget.Equal(deadline) {
				t.Fatal("供应商分段未共享一次预算")
			}
			result := `{"errcode":0,"result":{"suggest":"pass"}}`
			switch req.URL.Path {
			case "/cgi-bin/stable_token":
				result = `{"access_token":"fixture","expires_in":7200}`
			case "/wxa/msg_sec_check":
				var body struct {
					Content string `json:"content"`
					Scene   int    `json:"scene"`
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Scene != 3 {
					t.Fatalf("送检分段格式错误：%v", err)
				}
				chunks = append(chunks, body.Content)
				if failTail {
					if len(chunks) == 1 {
						result = `{"errcode":0,"result":{"suggest":"review"}}`
					} else if strings.HasSuffix(body.Content, tail) {
						return nil, context.DeadlineExceeded
					}
				}
			default:
				t.Fatal("无效供应商路径", req.URL.Path)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(result))}, nil
		})}
		wechat, err := gateway.NewWeChat(client, "fixture", "fixture", zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		err = checkWeChatTextChunks(ctx, wechat, "fixture", 3, text)
		cancel()
		if (failTail && !errors.Is(err, command.ErrUnavailable)) || (!failTail && err != nil) {
			t.Fatalf("长文审核结论错误：末段失败=%v，错误=%v", failTail, err)
		}
		if len(chunks) != 6 || !strings.HasSuffix(chunks[len(chunks)-1], tail) {
			t.Fatal("长文末尾未送检", len(chunks))
		}
		for i, chunk := range chunks {
			start := i * (2500 - 128)
			if chunk != string(text[start:min(start+2500, len(text))]) {
				t.Fatal("分段或重叠长度错误", i)
			}
		}
	}
}

type guideTextTransport func(*http.Request) (*http.Response, error)

func (fn guideTextTransport) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }
