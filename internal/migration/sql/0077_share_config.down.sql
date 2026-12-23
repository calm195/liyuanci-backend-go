DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.share_config_state WHERE draft_version <> 1 OR live_revision IS NOT NULL)
        OR EXISTS (SELECT 1 FROM public.share_config_releases)
        OR EXISTS (SELECT 1 FROM public.collection_configuration_actions WHERE target_kind = 'share_config')
        OR EXISTS (SELECT 1 FROM public.admin_accounts WHERE community_permissions ?| ARRAY['share_configuration','share_history']) THEN
        RAISE EXCEPTION '分享配置已使用或已授权，拒绝移除数据结构';
    END IF;
END $$;
DROP TABLE public.share_config_state;
DROP TABLE public.share_config_releases;
DROP INDEX public.collection_share_action_history_idx;
ALTER TABLE public.collection_configuration_actions
    DROP CONSTRAINT collection_configuration_actions_target_kind_check,
    ADD CONSTRAINT collection_configuration_actions_target_kind_check
        CHECK (target_kind IN ('event', 'banner', 'asset', 'hero'));
COMMENT ON COLUMN public.collection_configuration_actions.target_kind IS '活动、轮播、轮播素材或固定首图';
ALTER TABLE public.admin_accounts DROP CONSTRAINT admin_accounts_community_permissions_check,
    ADD CONSTRAINT admin_accounts_community_permissions_check CHECK (
        jsonb_typeof(community_permissions) = 'array' AND
        community_permissions <@ '["guide_recommendations","banner_configuration","activity_configuration","task_box_configuration","task_box_history"]'::jsonb
    );
