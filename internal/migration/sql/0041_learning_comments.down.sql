DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.learning_offering_comments)
        OR EXISTS (SELECT 1 FROM public.reports WHERE target_kind='learning_offering_comment')
        OR EXISTS (SELECT 1 FROM public.content_registry WHERE kind='learning_offering_comment') THEN
        RAISE EXCEPTION '已存在授课体验数据，禁止自动回退';
    END IF;
END $$;
DROP INDEX public.learning_offering_comment_report_target;
DROP INDEX public.learning_offering_comment_report_queue;
DROP INDEX public.learning_offering_comment_report_once;
ALTER TABLE public.reports DROP CONSTRAINT reports_target_kind_check;
ALTER TABLE public.reports ADD CONSTRAINT reports_target_kind_check CHECK(target_kind IN ('wish','wish_comment','application','message','story','account','whisper_post','whisper_comment'));
ALTER TABLE public.content_registry DROP CONSTRAINT content_registry_kind_check;
ALTER TABLE public.content_registry ADD CONSTRAINT content_registry_kind_check CHECK(kind IN ('wish','wish_comment','application','message','story','whisper_post','whisper_comment','whisper_nickname','whisper_capsule'));
DROP TABLE public.learning_offering_comments;
