ALTER TABLE public.command_receipts
    ADD COLUMN IF NOT EXISTS result_version_ref uuid,
    ADD COLUMN IF NOT EXISTS result_version bigint;
COMMENT ON COLUMN public.command_receipts.result_version_ref IS '命令提交的不可变资源引用，历史回执可为空';
COMMENT ON COLUMN public.command_receipts.result_version IS '命令提交的业务版本号，历史回执可为空';
