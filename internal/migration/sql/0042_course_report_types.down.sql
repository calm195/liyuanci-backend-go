DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.report_types WHERE scope <> 'general' OR sort_order <> 0)
        OR EXISTS (SELECT 1 FROM public.display_dictionary_actions WHERE source <> 'admin')
        OR EXISTS (SELECT 1 FROM public.display_dictionaries WHERE strict_course_reports) THEN
        RAISE EXCEPTION '存在课程举报配置或交付审计，禁止有损回退';
    END IF;
END $$;
ALTER TABLE public.display_dictionary_actions DROP CONSTRAINT display_dictionary_action_source,
    DROP COLUMN source, ALTER COLUMN actor_id SET NOT NULL;
COMMENT ON COLUMN public.display_dictionary_actions.actor_id IS '执行修改的管理员';
ALTER TABLE public.display_dictionaries DROP COLUMN strict_course_reports;
ALTER TABLE public.report_types DROP COLUMN sort_order, DROP COLUMN scope;
