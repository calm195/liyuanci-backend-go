package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

func commentExperienceV1(c *gin.Context) bool {
	h := c.Request.Header.Values("X-Comment-Experience-Version")
	return len(h) == 1 && h[0] == "1"
}

func commentContext(c *gin.Context) context.Context {
	ctx := c.Request.Context()
	if commentExperienceV1(c) {
		return command.WithCommentExperience(ctx)
	}
	return ctx
}

// CommentSwitches 按服务装配及环境控制新写入。不对旧包启用强制拒写。
type CommentSwitches struct{ Enabled, Wish, Whisper, Guide bool }

func (v CommentSwitches) capability(on bool) map[string]int {
	out := map[string]int{"read": 0, "write": 0, "reconcile": 0, "min_write": 0}
	if on {
		out["read"] = 1
		out["reconcile"] = 1
		if v.Enabled {
			out["write"] = 1
		}
	}
	return out
}

func (v CommentSwitches) handlesWrite(c *gin.Context) bool {
	switch c.FullPath() {
	case "/api/v1/wishes/:id/comments":
		return v.Wish && c.Request.Method == http.MethodPost
	case "/api/v1/me/wish-comments/:id":
		return v.Wish && c.Request.Method == http.MethodPut
	case "/api/v1/whispers/posts/:post_id/comments":
		return v.Whisper && c.Request.Method == http.MethodPost
	case "/api/v1/me/whispers/comments/:comment_id":
		return v.Whisper && c.Request.Method == http.MethodPut
	case "/api/v1/guides/:id/comments":
		return v.Guide && c.Request.Method == http.MethodPost
	}
	return false
}

// CommentExperience 注入跨模块读取能力。只对有明确声明的客户端扩展响应。
func CommentExperience(objects any, switches ...func() CommentSwitches) gin.HandlerFunc {
	signer, _ := objects.(contentquery.AvatarSigner)
	return func(c *gin.Context) {
		settings := CommentSwitches{}
		if len(switches) > 0 {
			settings = switches[0]()
		}
		c.Set("commentSwitches", settings)
		if strings.Contains(c.FullPath(), "comment") || strings.HasPrefix(c.FullPath(), "/api/v1/me/") {
			c.Header("Cache-Control", "no-store")
		}
		if values := c.Request.Header.Values("X-Comment-Reconcile"); len(values) != 0 && (!settings.handlesWrite(c) || !commentExperienceV1(c) || len(values) != 1 || values[0] != "1") {
			adminError(c, command.ErrInvalid)
			c.Abort()
			return
		}
		if commentExperienceV1(c) {
			c.Request = c.Request.WithContext(contentquery.WithAvatarSigner(commentContext(c), signer))
			c.Header("Cache-Control", "no-store")
		} else if len(c.Request.Header.Values("X-Comment-Experience-Version")) != 0 {
			adminError(c, command.ErrInvalid)
			c.Abort()
			return
		}
		c.Next()
	}
}

// RegisterCommentIdentities 注册本人署名候选和分域写入能力。
func RegisterCommentIdentities(r *gin.Engine, s *wish.Service) {
	for _, op := range []string{"comment-identities", "comment-capabilities"} {
		r.GET("/api/v1/me/"+op, func(c *gin.Context) {
			token, ok := bearer(c)
			if !ok {
				return
			}
			if c.Request.URL.RawQuery != "" || op == "comment-identities" && !commentExperienceV1(c) {
				returnInvalid(c)
				return
			}
			c.Header("Cache-Control", "no-store")
			result, e := s.CommentIdentities(commentContext(c), token, c.GetString("request_id"), op == "comment-capabilities")
			if e != nil {
				adminError(c, e)
				return
			}
			if op == "comment-capabilities" {
				v, _ := c.Get("commentSwitches")
				settings, _ := v.(CommentSwitches)
				result = gin.H{"wish": settings.capability(settings.Wish), "guide": settings.capability(settings.Guide), "whisper": settings.capability(settings.Whisper)}
			}
			adminResult(c, http.StatusOK, result)
		})
	}
}

// unwrapComment 将核实行为与普通提交隔离，头或原请求容器缺失均不得降级写入。
func unwrapComment(c *gin.Context, ctx context.Context, data []byte) (context.Context, []byte, error) {
	headers := c.Request.Header.Values("X-Comment-Reconcile")
	if len(headers) > 0 {
		if !commentExperienceV1(c) || len(headers) != 1 || headers[0] != "1" {
			return ctx, nil, command.ErrInvalid
		}
		fields, e := wishObject(data, []string{"original_request"})
		if e != nil || fields["original_request"] == nil {
			return ctx, nil, command.ErrInvalid
		}
		return command.WithCommentSave(ctx, true), fields["original_request"], nil
	}
	if commentExperienceV1(c) {
		if raw, ok := c.Get("commentSwitches"); ok {
			settings := raw.(CommentSwitches)
			if !settings.handlesWrite(c) || !settings.Enabled {
				return ctx, nil, command.ErrModeUnavailable
			}
		}
		ctx = command.WithCommentSave(ctx, false)
	}
	return ctx, data, nil
}

func parseWishComment(c *gin.Context, update bool) (context.Context, wish.CommentInput, error) {
	var in wish.CommentInput
	ctx := commentContext(c)
	raw, e := readWhisperJSON(c)
	if e != nil {
		return ctx, in, e
	}
	defer clear(raw)
	ctx, data, e := unwrapComment(c, ctx, raw)
	if e != nil {
		return ctx, in, e
	}
	keys := []string{"body", "kind", "expected_post_version", "expected_comments_epoch", "root_comment_id", "reply_to_comment_id"}
	if update {
		keys = append(keys, "expected_version")
	}
	if command.CommentExperience(ctx) {
		keys = append(keys, "identity", "expected_profile_version")
	}
	fields, e := wishObject(data, keys)
	if e != nil || fields["body"] == nil || json.Unmarshal(data, &in) != nil || in.ExpectedPostVersion < 1 || in.ExpectedCommentsEpoch < 1 || update && in.ExpectedVersion < 1 {
		return ctx, in, command.ErrInvalid
	}
	if !strictWhisperUnicode(data) || !whisperText(in.Body, 1, 500) || in.Kind != "" && in.Kind != "comment" && in.Kind != "author_supplement" ||
		(in.RootCommentID == nil) != (in.ReplyToCommentID == nil) ||
		in.Kind == "author_supplement" && (in.Identity != nil || in.RootCommentID != nil) ||
		command.CommentExperience(ctx) && !update && in.Kind != "author_supplement" && in.Identity == nil {
		return ctx, in, command.ErrInvalid
	}
	if in.Identity != nil {
		payload, _ := json.Marshal(map[string]json.RawMessage{"body": fields["body"], "identity": fields["identity"]})
		if _, e = decodeWhisperPost(payload, "create"); e != nil || in.ExpectedProfileVersion < 1 {
			return ctx, in, command.ErrInvalid
		}
	} else if fields["expected_profile_version"] != nil {
		return ctx, in, command.ErrInvalid
	}
	return ctx, in, nil
}
