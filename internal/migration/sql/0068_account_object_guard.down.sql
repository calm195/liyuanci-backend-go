-- 保留任务、进度及完成约束，回退后仍须停用不支持线上核验的旧消费者。
ALTER TABLE public.deletion_jobs DROP CONSTRAINT account_manifest_before_verification;
