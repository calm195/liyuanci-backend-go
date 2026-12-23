SELECT pg_advisory_xact_lock(724953128);

-- 兼容旧规则下已启用的多期数据。优先保留当前收集期，其次最早的预约，最后最近开盒期。
WITH clock AS (
    SELECT clock_timestamp() AS at
), retained AS (
    SELECT event.id
    FROM public.task_box_events event CROSS JOIN clock
    WHERE event.enabled
    ORDER BY CASE
        WHEN event.starts_at <= clock.at AND event.opens_at > clock.at THEN 0
        WHEN event.starts_at > clock.at THEN 1
        ELSE 2
    END, CASE WHEN event.starts_at > clock.at THEN event.starts_at END,
    event.opens_at DESC, event.id
    LIMIT 1
)
UPDATE public.task_box_events event
SET enabled = false,
    started = event.started OR event.starts_at <= clock.at,
    version = event.version + 1,
    epoch = event.epoch + 1,
    updated_at = clock.at
FROM clock, retained
WHERE event.enabled AND event.id <> retained.id;

CREATE UNIQUE INDEX task_box_single_enabled ON public.task_box_events (enabled) WHERE enabled;
COMMENT ON INDEX public.task_box_single_enabled IS '任务盒活动最多一期启用，预约与首页入口共用名额';
