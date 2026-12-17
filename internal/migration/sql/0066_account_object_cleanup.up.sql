-- 存量回执的 completed 只代表数据库清理，不补造线上文件核验记录。
ALTER TABLE public.deletion_jobs
    ADD COLUMN online_cleanup boolean NOT NULL DEFAULT false,
    ADD COLUMN manifest_hash bytea CHECK (manifest_hash IS NULL OR octet_length(manifest_hash)=32),
    ADD COLUMN objects_verified boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT account_online_completion CHECK (
        (NOT online_cleanup AND manifest_hash IS NULL AND NOT objects_verified)
        OR (online_cleanup AND scope='account' AND
            (phase<>'completed' OR (manifest_hash IS NOT NULL AND objects_verified AND target_ref IS NULL)))
    );
COMMENT ON COLUMN public.deletion_jobs.online_cleanup IS '任务需要清除并核验线上私有对象，存量回执保持数据库口径';
COMMENT ON COLUMN public.deletion_jobs.manifest_hash IS '加密恢复清单的内容认证摘要，空清单也必须封存';
COMMENT ON COLUMN public.deletion_jobs.objects_verified IS '当前清单内所有应删线上对象已完成不存在性核验';

CREATE TABLE public.deletion_object_items (
    job_id uuid NOT NULL REFERENCES public.deletion_jobs(job_id) ON DELETE CASCADE,
    item_hash bytea NOT NULL CHECK (octet_length(item_hash)=32),
    available_at timestamptz NOT NULL,
    lease_version bigint NOT NULL DEFAULT 0 CHECK (lease_version>=0),
    lease_until timestamptz,
    verified_at timestamptz,
    PRIMARY KEY (job_id,item_hash),
    CHECK (verified_at IS NULL OR (lease_until IS NULL AND verified_at>=available_at))
);
COMMENT ON TABLE public.deletion_object_items IS '账号线上对象清理进度，定位密文由独立恢复清单保管';
COMMENT ON COLUMN public.deletion_object_items.job_id IS '所属注销任务';
COMMENT ON COLUMN public.deletion_object_items.item_hash IS '按任务绑定存储域、对象键及内容版本的认证摘要';
COMMENT ON COLUMN public.deletion_object_items.available_at IS '上传和原清理租约届满后可执行删除的最早时间';
COMMENT ON COLUMN public.deletion_object_items.lease_version IS '认领代次，迟到结果不得落库';
COMMENT ON COLUMN public.deletion_object_items.lease_until IS '本次外部清理的排他租约截止时间';
COMMENT ON COLUMN public.deletion_object_items.verified_at IS '确认对象已不存在的数据库时间';
ALTER TABLE public.deletion_object_items ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.deletion_object_items FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.deletion_object_items USING (true) WITH CHECK (true);
REVOKE ALL ON public.deletion_object_items FROM PUBLIC;
