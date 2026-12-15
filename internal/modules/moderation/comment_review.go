package moderation

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"unicode"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// CommentReviewEvidence 仅作为已授权的单件评论详情返回。
type CommentReviewEvidence struct {
	RequiresNicknameReview *bool  `json:"requires_nickname_review,omitempty"`
	ProcessingStatus       string `json:"processing_status,omitempty"`
	NicknameResult         string `json:"nickname_result,omitempty"`
	CandidateToken         string `json:"candidate_token,omitempty"`
}

// nicknameProof 与候选一同加密保存。摘要与处理策略均不作为响应字段。
type nicknameProof struct {
	Task, Policy, Result, InputDigest, OutputDigest string
	Version                                         int64
}

const nicknamePolicy = "comment-nickname-v1"

var contactPattern = regexp.MustCompile(`(?i)(?:https?://|www\.)\S+|[\w.+-]+@[\w.-]+\.[a-z]{2,}|(?:[0-9][ -]?){7,}|(?:微信|weixin|vx|qq)\s*[:：号]?\s*[a-z0-9_-]{5,}`)

func nicknameDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// checkNickname 再检查分析器输出。无命中时也不能将原昵称直接视作安全候选。
func checkNickname(task entity.ModerationTask, original, proposed string) (*nicknameProof, string, error) {
	p := &nicknameProof{Task: task.ID, Version: task.ContentVersion, Policy: nicknamePolicy, InputDigest: nicknameDigest(original), Result: "absent"}
	if original == "" && proposed == "" {
		p.OutputDigest = nicknameDigest("")
		return p, "", nil
	}
	value := strings.TrimSpace(contactPattern.ReplaceAllString(proposed, "[已脱敏]"))
	if original == "" || !text(value, 40) || strings.IndexFunc(value, unicode.IsControl) >= 0 || contactPattern.MatchString(value) {
		return nil, "", command.ErrUnavailable
	}
	p.OutputDigest = nicknameDigest(value)
	p.Result = "unchanged"
	if value != original {
		p.Result = "masked"
	}
	return p, value, nil
}

func (p *nicknameProof) valid(task entity.ModerationTask, value string) bool {
	if p == nil || p.Task != task.ID || p.Version != task.ContentVersion || p.Policy != nicknamePolicy || p.OutputDigest != nicknameDigest(value) || len(p.InputDigest) != 64 {
		return false
	}
	if p.Result == "absent" {
		return value == "" && p.InputDigest == p.OutputDigest
	}
	return text(value, 40) && p.InputDigest != nicknameDigest("") && !contactPattern.MatchString(value) && (p.Result == "masked" && p.InputDigest != p.OutputDigest || p.Result == "unchanged" && p.InputDigest == p.OutputDigest)
}

func (s *Service) commentEvidence(actor string, task entity.ModerationTask, scan entity.ModerationScan, semi bool, proof *nicknameProof, value string) CommentReviewEvidence {
	required := semi
	out := CommentReviewEvidence{RequiresNicknameReview: &required, ProcessingStatus: "unavailable"}
	if !semi && proof == nil && value == "" {
		out.ProcessingStatus = "ready"
		out.NicknameResult = "absent"
		return out
	}
	if !proof.valid(task, value) || (!semi && proof.Result != "absent") {
		return out
	}
	required = proof.Result != "absent"
	out.ProcessingStatus = "ready"
	out.NicknameResult = proof.Result
	if required {
		out.CandidateToken = s.digest([]any{"comment-candidate", actor, task.ID, task.Version, task.ContentVersion, proof, sha256.Sum256(scan.ProjectionCipher)})
	}
	return out
}

func (m CommentReviewEvidence) validateDecision(ctx context.Context, current, expected int64, candidate string) error {
	if expected != 0 && expected != current {
		return command.ErrVersionConflict
	}
	if m.ProcessingStatus == "unavailable" {
		return command.ErrUnavailable
	}
	if m.RequiresNicknameReview != nil && *m.RequiresNicknameReview {
		if !command.CommentExperience(ctx) || expected != current || candidate == "" || !hmac.Equal([]byte(candidate), []byte(m.CandidateToken)) {
			return command.ErrVersionConflict
		}
	} else if candidate != "" {
		return command.ErrInvalid
	}
	return nil
}

func (s *Service) wishCommentEvidence(actor string, row current, scan entity.ModerationScan, candidate reviewProjection) (CommentReviewEvidence, string) {
	var value string
	if candidate.CommentIdentity != nil {
		value = candidate.CommentIdentity.Label
	}
	mode := row.commentVersion.IdentityMode
	meta := s.commentEvidence(actor, row.task, scan, mode != nil && *mode == "semi", candidate.NicknameProof, value)
	if meta.CandidateToken == "" {
		value = ""
	}
	return meta, value
}
