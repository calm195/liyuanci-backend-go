-- 重试元数据跟随行及正文代次，删除记录时同步清理，不存载荷或错误原文。
ALTER TABLE public.task_box_entries
    ADD COLUMN screen_attempts integer NOT NULL DEFAULT 0 CHECK (screen_attempts >= 0),
    ADD COLUMN screen_next_at timestamptz,
    ADD COLUMN screen_attention boolean NOT NULL DEFAULT false;
COMMENT ON COLUMN public.task_box_entries.screen_attempts IS '当前正文版本因载荷无效导致的连续失败次数';
COMMENT ON COLUMN public.task_box_entries.screen_next_at IS '当前版本最早重试筛查时间';
COMMENT ON COLUMN public.task_box_entries.screen_attention IS '当前版本筛查失败达到上限，保持待审直至修复';
