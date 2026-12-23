-- 已产生期次或心愿时禁止将其回退成无归属的普通内容。
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM public.task_box_events) THEN
        RAISE EXCEPTION '存在任务盒活动，不能删除已启用的结构';
    END IF;
END $$;
ALTER TABLE public.wishes
    DROP CONSTRAINT wishes_category_check,
    DROP CONSTRAINT wishes_duration_days_check,
    DROP CONSTRAINT wishes_check,
    DROP COLUMN task_box_epoch,
    DROP COLUMN task_box_event_id,
    ALTER COLUMN duration_days SET NOT NULL;
ALTER TABLE public.wishes
    ADD CONSTRAINT wishes_category_check CHECK (category IN ('help','team','items','dating','skill_exchange','other')),
    ADD CONSTRAINT wishes_duration_days_check CHECK (duration_days BETWEEN 1 AND 90),
    ADD CONSTRAINT wishes_check CHECK (state NOT IN ('published','matching') OR
        (published_at IS NOT NULL AND expires_at IS NOT NULL));
COMMENT ON COLUMN public.wishes.duration_days IS '有效期整数天数，默认七天，允许一至九十天';
COMMENT ON COLUMN public.wishes.expires_at IS '当前权威到期时间，查询必须实时复核';
DROP TABLE public.task_box_events;
