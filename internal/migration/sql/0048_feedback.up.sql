CREATE TABLE public.feedback (
    id uuid PRIMARY KEY,
    account_id uuid NOT NULL REFERENCES public.accounts(id),
    version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','resolved')),
    body_cipher jsonb NOT NULL CHECK (jsonb_typeof(body_cipher) = 'object'),
    reply_cipher jsonb CHECK (jsonb_typeof(reply_cipher) = 'object'),
    resolved_by uuid REFERENCES public.admin_accounts(id),
    resolved_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT feedback_resolution_check CHECK (
        (status = 'pending' AND reply_cipher IS NULL AND resolved_by IS NULL AND resolved_at IS NULL)
        OR (status = 'resolved' AND reply_cipher IS NOT NULL AND resolved_by IS NOT NULL AND resolved_at IS NOT NULL)
    )
);
CREATE INDEX feedback_account_idx ON public.feedback (account_id);
CREATE INDEX feedback_pending_idx ON public.feedback (created_at, id) WHERE status = 'pending';
CREATE INDEX feedback_resolved_idx ON public.feedback (resolved_at DESC, id) WHERE status = 'resolved';
CREATE UNIQUE INDEX notifications_feedback_reply_idx ON public.notifications (target_ref) WHERE type = 'feedback_reply';

COMMENT ON TABLE public.feedback IS '仅本人及授权运营可访问的意见反馈';
COMMENT ON COLUMN public.feedback.id IS '随机反馈标识';
COMMENT ON COLUMN public.feedback.account_id IS '反馈提交账号';
COMMENT ON COLUMN public.feedback.version IS '反馈并发控制版本';
COMMENT ON COLUMN public.feedback.status IS '待处理或已办结状态';
COMMENT ON COLUMN public.feedback.body_cipher IS '按反馈标识绑定的正文密文';
COMMENT ON COLUMN public.feedback.reply_cipher IS '按独立回复用途保护的密文';
COMMENT ON COLUMN public.feedback.resolved_by IS '办结操作所属后台账号';
COMMENT ON COLUMN public.feedback.resolved_at IS '办结完成时间';
COMMENT ON COLUMN public.feedback.created_at IS '首次提交时间';
