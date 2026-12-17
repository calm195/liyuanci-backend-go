-- 旧清理器只会直接删除业务行再标记 verifying。让这一整笔事务在缺失清单时回滚，
-- 保留资产归属和加密定位依据。历史数据库口径任务及证据任务仍按原路径处理。
ALTER TABLE public.deletion_jobs
    ADD CONSTRAINT account_manifest_before_verification CHECK (
        NOT online_cleanup OR phase <> 'verifying' OR (
            manifest_hash IS NOT NULL AND target_ref IS NOT NULL
            AND subject_ref IS NULL AND NOT objects_verified
        )
    );
