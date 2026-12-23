-- 若已有独立证据，约束收紧将中止回退，禁止以删除证据换取回退。
ALTER TABLE public.task_box_entries DROP COLUMN screening;
ALTER TABLE evidence.crisis_cases DROP CONSTRAINT crisis_cases_content_type_check,
 ADD CONSTRAINT crisis_cases_content_type_check CHECK(content_type IN
 ('wish','wish_comment','application','message','story','whisper_post','whisper_comment','whisper_nickname','whisper_capsule'));
