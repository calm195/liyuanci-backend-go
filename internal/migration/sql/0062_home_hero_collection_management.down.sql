DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.collection_events WHERE deleted)
        OR EXISTS (SELECT 1 FROM public.community_home_heroes
            WHERE crop_x <> 50 OR crop_y <> 50 OR crop_scale <> 1 OR image_asset_id = 'home-hero-original')
        OR EXISTS (SELECT 1 FROM public.community_home_banners WHERE image_asset_id = 'home-hero-original')
        OR EXISTS (SELECT 1 FROM public.collection_configuration_actions
            WHERE target_id = '59a00000-0000-4000-8000-000000000003'
               OR before->>'ImageAssetID' = 'home-hero-original'
               OR after->>'ImageAssetID' = 'home-hero-original') THEN
        RAISE EXCEPTION '首图裁切、原始首图素材或征集删除已使用，拒绝丢弃数据';
    END IF;
END $$;

ALTER TABLE public.collection_events DROP CONSTRAINT collection_events_deleted_public_state_check, DROP COLUMN deleted;
ALTER TABLE public.community_home_heroes
    DROP CONSTRAINT community_home_heroes_default_crop_check,
    DROP COLUMN crop_x, DROP COLUMN crop_y, DROP COLUMN crop_scale;

SET CONSTRAINTS public.community_banner_asset_current_image_fk DEFERRED;
DELETE FROM public.community_banner_asset_images WHERE id = 'home-hero-original';
DELETE FROM public.community_banner_assets WHERE id = '59a00000-0000-4000-8000-000000000003';
SET CONSTRAINTS public.community_banner_asset_current_image_fk IMMEDIATE;

ALTER TABLE public.community_banner_assets DROP CONSTRAINT community_banner_assets_original_hero_check;
ALTER TABLE public.community_banner_asset_images
    DROP CONSTRAINT community_banner_asset_images_builtin_object_check,
    ADD CONSTRAINT community_banner_asset_images_check1 CHECK ((id IN ('pavilion', 'koi')) = (object_key IS NULL));
