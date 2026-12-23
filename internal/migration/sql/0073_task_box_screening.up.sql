ALTER TABLE public.task_box_entries ADD COLUMN screening text NOT NULL DEFAULT 'queued'
 CHECK (screening IN ('queued','clear','isolated'));
COMMENT ON COLUMN public.task_box_entries.screening IS '词库待筛查、可人工审核或转危机隔离';
UPDATE public.task_box_entries SET screening='clear' WHERE status<>'pending';
CREATE INDEX task_box_scan_due ON public.task_box_entries(created_at,id)
 WHERE status='pending' AND screening IN ('queued','isolated');
ALTER TABLE evidence.crisis_cases DROP CONSTRAINT crisis_cases_content_type_check,
 ADD CONSTRAINT crisis_cases_content_type_check CHECK(content_type IN
 ('wish','wish_comment','application','message','story','whisper_post','whisper_comment','whisper_nickname','whisper_capsule','task_box_task','task_box_feedback','task_box_reply','task_box_report'));
