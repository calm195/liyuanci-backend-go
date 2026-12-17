ALTER TABLE public.deletion_jobs ADD COLUMN recovery_round uuid;
COMMENT ON COLUMN public.deletion_jobs.recovery_round IS '最近一次显式账号恢复的随机轮次，同轮中断后保留线上核验进度';

-- 临时键按会话、幂等键和上传意图生成，数据库仅保留不可逆摘要和注销核验所需的最少信息。
CREATE TABLE public.student_media_reservations (
    id text PRIMARY KEY CHECK (id ~ '^[a-f0-9]{64}$'),
    owner_id uuid NOT NULL REFERENCES public.accounts(id),
    purpose text NOT NULL CHECK (purpose IN ('avatar', 'wish', 'whisper')),
    upload_until timestamptz NOT NULL
);
CREATE INDEX student_media_owner ON public.student_media_reservations (owner_id, id);
COMMENT ON TABLE public.student_media_reservations IS '学生直传原图写入预约，注销时移交独立加密清单';
COMMENT ON COLUMN public.student_media_reservations.id IS '临时对象键的认证摘要，不保存会话、原文件名和签名表单';
COMMENT ON COLUMN public.student_media_reservations.owner_id IS '签发时已核验的学生账号';
COMMENT ON COLUMN public.student_media_reservations.purpose IS '直传用途，限定头像、心愿或悄悄话';
COMMENT ON COLUMN public.student_media_reservations.upload_until IS '同一临时对象最近一次写入授权的最晚到期时间';
ALTER TABLE public.student_media_reservations ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.student_media_reservations FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.student_media_reservations USING (true) WITH CHECK (true);
REVOKE ALL ON public.student_media_reservations FROM PUBLIC;
