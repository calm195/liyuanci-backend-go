ALTER TABLE public.community_banner_asset_images
    DROP CONSTRAINT community_banner_asset_images_check1,
    ADD CONSTRAINT community_banner_asset_images_builtin_object_check
        CHECK ((id IN ('pavilion', 'koi', 'home-hero-original')) = (object_key IS NULL));

ALTER TABLE public.community_banner_assets
    ADD CONSTRAINT community_banner_assets_original_hero_check
        CHECK (id <> '59a00000-0000-4000-8000-000000000003' OR (NOT deleted AND current_image_id = 'home-hero-original'));

SET CONSTRAINTS public.community_banner_asset_current_image_fk DEFERRED;
INSERT INTO public.community_banner_assets (id, title, version, current_image_id, created_at)
VALUES ('59a00000-0000-4000-8000-000000000003', '原始首图', 1, 'home-hero-original', '2026-12-10 00:00:00+08');
INSERT INTO public.community_banner_asset_images (id, asset_id, media_type, created_at)
VALUES ('home-hero-original', '59a00000-0000-4000-8000-000000000003', 'image/jpeg', '2026-12-10 00:00:00+08');
SET CONSTRAINTS public.community_banner_asset_current_image_fk IMMEDIATE;

ALTER TABLE public.community_home_heroes
    ADD COLUMN crop_x double precision NOT NULL DEFAULT 50 CHECK (crop_x BETWEEN 0 AND 100),
    ADD COLUMN crop_y double precision NOT NULL DEFAULT 50 CHECK (crop_y BETWEEN 0 AND 100),
    ADD COLUMN crop_scale double precision NOT NULL DEFAULT 1 CHECK (crop_scale BETWEEN 1 AND 3),
    ADD CONSTRAINT community_home_heroes_default_crop_check
        CHECK (image_asset_id IS NOT NULL OR (crop_x = 50 AND crop_y = 50 AND crop_scale = 1));
COMMENT ON COLUMN public.community_home_heroes.crop_x IS '首图裁切缩放原点横向百分比';
COMMENT ON COLUMN public.community_home_heroes.crop_y IS '首图裁切缩放原点纵向百分比';
COMMENT ON COLUMN public.community_home_heroes.crop_scale IS '首图在满幅裁切后的等比缩放量';

ALTER TABLE public.collection_events
    ADD COLUMN deleted boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT collection_events_deleted_public_state_check CHECK (NOT deleted OR NOT published);
COMMENT ON COLUMN public.collection_events.deleted IS '已删除不再收件或公开，保留既有投稿与回执';

UPDATE public.command_receipts
SET lifecycle_bound = true
WHERE actor_kind = 'admin'
  AND command_kind = 'POST /api/v1/admin/events'
  AND NOT lifecycle_bound;
