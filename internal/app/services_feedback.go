package app

import "github.com/calm195/liyuanci-backend-go/internal/modules/feedback"

// buildFeedback 反馈和通知共享业务库及命令预算。
func (s *serviceSet) buildFeedback(d ServiceDependencies, cfg ServiceConfig) error {
	if s.chats == nil {
		return nil
	}
	service, err := feedback.New(d.StudentDB, d.Logger, d.Codec, cfg.Auth.Command, cfg.Verification.ReceiptKey)
	if err == nil {
		s.feedback = service
	}
	return err
}
