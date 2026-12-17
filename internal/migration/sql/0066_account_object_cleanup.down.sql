DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.deletion_jobs WHERE online_cleanup) THEN
        RAISE EXCEPTION '仍有新版注销任务或回执，禁止清空线上清理依据';
    END IF;
END $$;
DROP TABLE public.deletion_object_items;
ALTER TABLE public.deletion_jobs DROP CONSTRAINT account_online_completion,
    DROP COLUMN objects_verified, DROP COLUMN manifest_hash, DROP COLUMN online_cleanup;
