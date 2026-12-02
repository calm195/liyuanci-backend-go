ALTER TABLE public.report_types
    ADD COLUMN scope text NOT NULL DEFAULT 'general' CHECK (scope IN ('general','learning_offering_comment')),
    ADD COLUMN sort_order integer NOT NULL DEFAULT 0 CHECK (sort_order >= 0);
COMMENT ON COLUMN public.report_types.scope IS '举报类型适用对象，旧类型默认通用';
COMMENT ON COLUMN public.report_types.sort_order IS '同场景中的显示顺序，相同时按代码排序';

ALTER TABLE public.display_dictionaries
    ADD COLUMN strict_course_reports boolean NOT NULL DEFAULT false;
COMMENT ON COLUMN public.display_dictionaries.strict_course_reports IS '是否结束旧版课程举报提交通用原因的兼容期';

ALTER TABLE public.display_dictionary_actions
    ALTER COLUMN actor_id DROP NOT NULL,
    ADD COLUMN source text NOT NULL DEFAULT 'admin',
    ADD CONSTRAINT display_dictionary_action_source CHECK (
        (source = 'admin' AND actor_id IS NOT NULL) OR
        (source IN ('course_report_init','course_report_policy') AND actor_id IS NULL)
    );
COMMENT ON COLUMN public.display_dictionary_actions.source IS '字典修改来源：后台管理员、离线课程原因初始化或兼容策略切换';
COMMENT ON COLUMN public.display_dictionary_actions.actor_id IS '后台修改人，离线命令为空';
