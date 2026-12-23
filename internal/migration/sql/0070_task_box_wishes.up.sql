CREATE TABLE public.task_box_events (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    description text NOT NULL,
    starts_at timestamptz NOT NULL,
    opens_at timestamptz NOT NULL CHECK (opens_at > starts_at),
    enabled boolean NOT NULL DEFAULT false,
    version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
    epoch bigint NOT NULL DEFAULT 1 CHECK (epoch >= 0),
    category text NOT NULL,
    tag text NOT NULL,
    kinds jsonb NOT NULL CHECK (jsonb_typeof(kinds) = 'array' AND jsonb_array_length(kinds) > 0),
    started boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
COMMENT ON TABLE public.task_box_events IS '任务盒独立活动期次与收集时段';
COMMENT ON COLUMN public.task_box_events.id IS '任务盒活动标识';
COMMENT ON COLUMN public.task_box_events.name IS '活动名称';
COMMENT ON COLUMN public.task_box_events.description IS '活动说明';
COMMENT ON COLUMN public.task_box_events.starts_at IS '开始收集时刻，包含边界';
COMMENT ON COLUMN public.task_box_events.opens_at IS '统一开盒时刻，同时停止收集';
COMMENT ON COLUMN public.task_box_events.enabled IS '首页入口及收集是否启用，不影响开盒';
COMMENT ON COLUMN public.task_box_events.version IS '活动配置乐观版本';
COMMENT ON COLUMN public.task_box_events.epoch IS '活动收集代次，防止停收前的稿件恢复后自动发布';
COMMENT ON COLUMN public.task_box_events.category IS '当期临时心愿分类名称';
COMMENT ON COLUMN public.task_box_events.tag IS '当期锁定活动标签';
COMMENT ON COLUMN public.task_box_events.kinds IS '有序任务类别名称数组';
COMMENT ON COLUMN public.task_box_events.started IS '期次已开始收集的持久标记，关闭后保留';
COMMENT ON COLUMN public.task_box_events.created_at IS '创建时刻';
COMMENT ON COLUMN public.task_box_events.updated_at IS '最近修改时刻';
ALTER TABLE public.task_box_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.task_box_events FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.task_box_events USING (true) WITH CHECK (true);
REVOKE ALL ON public.task_box_events FROM PUBLIC;
CREATE INDEX task_box_schedule ON public.task_box_events (opens_at, starts_at) WHERE enabled OR started;

-- 仅有明确期次的任务盒能省略有效期，普通心愿继续执行原有上限和发布约束。
ALTER TABLE public.wishes
    ADD COLUMN task_box_event_id uuid REFERENCES public.task_box_events(id),
    ADD COLUMN task_box_epoch bigint NOT NULL DEFAULT 0 CHECK (task_box_epoch >= 0),
    ALTER COLUMN duration_days DROP NOT NULL,
    DROP CONSTRAINT wishes_category_check,
    DROP CONSTRAINT wishes_duration_days_check,
    DROP CONSTRAINT wishes_check;
ALTER TABLE public.wishes
    ADD CONSTRAINT wishes_category_check CHECK (
        (task_box_event_id IS NULL AND task_box_epoch = 0 AND category IN ('help','team','items','dating','skill_exchange','other'))
        OR (task_box_event_id IS NOT NULL AND category = 'task_box'
            AND state IN ('draft','pending_review','rejected','ready','published','withdrawn'))
    ),
    ADD CONSTRAINT wishes_duration_days_check CHECK (
        (task_box_event_id IS NULL AND duration_days IS NOT NULL AND duration_days BETWEEN 1 AND 90)
        OR (task_box_event_id IS NOT NULL AND duration_days IS NULL AND expires_at IS NULL AND NOT refresh_on_publish)
    ),
    ADD CONSTRAINT wishes_check CHECK (state NOT IN ('published','matching') OR
        (published_at IS NOT NULL AND (task_box_event_id IS NOT NULL OR expires_at IS NOT NULL)));
COMMENT ON COLUMN public.wishes.task_box_event_id IS '任务盒所属活动，普通心愿为空';
COMMENT ON COLUMN public.wishes.task_box_epoch IS '最近送审时的收集代次，普通心愿为零';
COMMENT ON COLUMN public.wishes.duration_days IS '普通心愿有效期一至九十天，任务盒无期限';
COMMENT ON COLUMN public.wishes.expires_at IS '普通心愿当前权威到期时间，任务盒永远为空';
CREATE INDEX wish_task_box_list ON public.wishes(task_box_event_id, published_at DESC, id DESC)
    WHERE task_box_event_id IS NOT NULL AND state='published' AND NOT operational_hidden;
