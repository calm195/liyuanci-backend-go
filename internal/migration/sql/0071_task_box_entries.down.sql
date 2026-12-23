DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM public.task_box_entries) OR EXISTS (SELECT 1 FROM public.task_box_logs) THEN
  RAISE EXCEPTION '任务盒数据非空，不可降级';
 END IF;
END $$;
DROP TABLE public.task_box_logs;
DROP TABLE public.task_box_entries;
ALTER TABLE public.admin_accounts DROP CONSTRAINT admin_accounts_community_permissions_check,
 ADD CONSTRAINT admin_accounts_community_permissions_check CHECK (jsonb_typeof(community_permissions)='array' AND
 community_permissions <@ '["guide_recommendations","banner_configuration","activity_configuration"]'::jsonb);

ALTER TABLE public.student_media_reservations DROP CONSTRAINT student_media_reservations_purpose_check,
 ADD CONSTRAINT student_media_reservations_purpose_check CHECK(purpose IN ('avatar','wish','whisper'));
