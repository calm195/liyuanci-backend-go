DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.community_home_banners WHERE deleted)
        OR EXISTS (SELECT 1 FROM public.collection_configuration_actions WHERE target_kind IN ('asset', 'hero'))
        OR EXISTS (SELECT 1 FROM public.community_banner_asset_images WHERE object_key IS NOT NULL)
        OR EXISTS (SELECT 1 FROM public.community_home_heroes WHERE version <> 1) THEN
        RAISE EXCEPTION '轮播素材或固定首图已使用，拒绝移除数据结构';
    END IF;
END $$;

ALTER TABLE public.collection_configuration_actions
    DROP CONSTRAINT collection_configuration_actions_target_kind_check,
    ADD CONSTRAINT collection_configuration_actions_target_kind_check CHECK (target_kind IN ('event', 'banner'));
COMMENT ON COLUMN public.collection_configuration_actions.target_kind IS '配置对象类型';

DROP TABLE public.community_home_heroes;
DROP INDEX public.community_home_banners_image_reference_idx;
ALTER TABLE public.community_home_banners
    DROP CONSTRAINT community_home_banners_image_asset_fk,
    DROP CONSTRAINT community_home_banners_delete_state,
    DROP COLUMN deleted;
COMMENT ON COLUMN public.community_home_banners.image_asset_id IS '已核准的固定素材编号';

ALTER TABLE public.community_banner_assets DROP CONSTRAINT community_banner_asset_current_image_fk;
DROP TABLE public.community_banner_asset_images;
DROP TABLE public.community_banner_assets;
