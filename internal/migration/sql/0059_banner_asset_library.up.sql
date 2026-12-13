CREATE TABLE public.community_banner_assets (
    id uuid PRIMARY KEY,
    title text NOT NULL CHECK (btrim(title) <> ''),
    version bigint NOT NULL CHECK (version > 0),
    current_image_id text NOT NULL,
    created_at timestamptz NOT NULL,
    deleted boolean NOT NULL DEFAULT false
);
COMMENT ON TABLE public.community_banner_assets IS '运营轮播与固定首图的素材目录';
COMMENT ON COLUMN public.community_banner_assets.id IS '素材稳定标识';
COMMENT ON COLUMN public.community_banner_assets.title IS '素材目录名称';
COMMENT ON COLUMN public.community_banner_assets.version IS '目录修改乐观版本';
COMMENT ON COLUMN public.community_banner_assets.current_image_id IS '默认选用的最近审核通过图片版本';
COMMENT ON COLUMN public.community_banner_assets.created_at IS '素材创建时刻';
COMMENT ON COLUMN public.community_banner_assets.deleted IS '是否已从目录移除';

CREATE TABLE public.community_banner_asset_images (
    id text PRIMARY KEY,
    asset_id uuid NOT NULL REFERENCES public.community_banner_assets(id),
    object_key text UNIQUE,
    object_version text,
    media_type text NOT NULL CHECK (media_type IN ('image/png', 'image/jpeg')),
    created_at timestamptz NOT NULL,
    UNIQUE (asset_id, id),
    CHECK ((object_key IS NULL) = (object_version IS NULL)),
    CHECK ((id IN ('pavilion', 'koi')) = (object_key IS NULL))
);
COMMENT ON TABLE public.community_banner_asset_images IS '已审核的不可变轮播图片版本';
COMMENT ON COLUMN public.community_banner_asset_images.id IS '图片版本标识，保留已有预置图片标识';
COMMENT ON COLUMN public.community_banner_asset_images.asset_id IS '所属素材目录标识';
COMMENT ON COLUMN public.community_banner_asset_images.object_key IS '私有图片对象名，预置图片为空';
COMMENT ON COLUMN public.community_banner_asset_images.object_version IS '已审核对象的不可变版本';
COMMENT ON COLUMN public.community_banner_asset_images.media_type IS '图片实际媒体类型';
COMMENT ON COLUMN public.community_banner_asset_images.created_at IS '图片版本创建时刻';

ALTER TABLE public.community_banner_assets
    ADD CONSTRAINT community_banner_asset_current_image_fk
    FOREIGN KEY (id, current_image_id) REFERENCES public.community_banner_asset_images(asset_id, id)
    DEFERRABLE INITIALLY DEFERRED;

INSERT INTO public.community_banner_assets (id, title, version, current_image_id, created_at)
VALUES ('59a00000-0000-4000-8000-000000000001', '池畔水榭', 1, 'pavilion', '2026-12-10 00:00:00+08'),
       ('59a00000-0000-4000-8000-000000000002', '小鲤鱼', 1, 'koi', '2026-12-10 00:00:00+08');
INSERT INTO public.community_banner_asset_images (id, asset_id, media_type, created_at)
VALUES ('pavilion', '59a00000-0000-4000-8000-000000000001', 'image/png', '2026-12-10 00:00:00+08'),
       ('koi', '59a00000-0000-4000-8000-000000000002', 'image/png', '2026-12-10 00:00:00+08');
SET CONSTRAINTS public.community_banner_asset_current_image_fk IMMEDIATE;

ALTER TABLE public.community_home_banners
    ADD COLUMN deleted boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT community_home_banners_delete_state CHECK (NOT deleted OR NOT online),
    ADD CONSTRAINT community_home_banners_image_asset_fk
        FOREIGN KEY (image_asset_id) REFERENCES public.community_banner_asset_images(id);
COMMENT ON COLUMN public.community_home_banners.deleted IS '下线后移除轮播的标记，保留历史及重复请求回执';
COMMENT ON COLUMN public.community_home_banners.image_asset_id IS '已审核的具体图片版本标识';
CREATE INDEX community_home_banners_image_reference_idx
    ON public.community_home_banners (image_asset_id) WHERE NOT deleted;

CREATE TABLE public.community_home_heroes (
    id uuid PRIMARY KEY CHECK (id = '59b00000-0000-4000-8000-000000000001'),
    version bigint NOT NULL CHECK (version > 0),
    image_asset_id text REFERENCES public.community_banner_asset_images(id),
    kicker text NOT NULL DEFAULT '',
    title text NOT NULL DEFAULT '',
    subtitle text NOT NULL DEFAULT '',
    CHECK (
        (image_asset_id IS NULL AND kicker = '' AND title = '' AND subtitle = '')
        OR (image_asset_id IS NOT NULL AND btrim(kicker) <> '' AND btrim(title) <> '' AND btrim(subtitle) <> '')
    )
);
COMMENT ON TABLE public.community_home_heroes IS '首页固定首图唯一已发布配置';
COMMENT ON COLUMN public.community_home_heroes.id IS '固定首图单例及命令标识';
COMMENT ON COLUMN public.community_home_heroes.version IS '发布或恢复默认的乐观版本';
COMMENT ON COLUMN public.community_home_heroes.image_asset_id IS '自定义图片版本，空值表示使用小程序包内默认首图';
COMMENT ON COLUMN public.community_home_heroes.kicker IS '首图引导文字';
COMMENT ON COLUMN public.community_home_heroes.title IS '首图主标题';
COMMENT ON COLUMN public.community_home_heroes.subtitle IS '首图副标题';
INSERT INTO public.community_home_heroes (id, version) VALUES ('59b00000-0000-4000-8000-000000000001', 1);

ALTER TABLE public.collection_configuration_actions
    DROP CONSTRAINT collection_configuration_actions_target_kind_check,
    ADD CONSTRAINT collection_configuration_actions_target_kind_check
        CHECK (target_kind IN ('event', 'banner', 'asset', 'hero'));
COMMENT ON COLUMN public.collection_configuration_actions.target_kind IS '活动、轮播、轮播素材或固定首图';

ALTER TABLE public.community_banner_assets ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.community_banner_assets FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.community_banner_assets USING (true) WITH CHECK (true);
ALTER TABLE public.community_banner_asset_images ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.community_banner_asset_images FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.community_banner_asset_images USING (true) WITH CHECK (true);
ALTER TABLE public.community_home_heroes ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.community_home_heroes FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.community_home_heroes USING (true) WITH CHECK (true);
