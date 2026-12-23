ALTER TABLE public.admin_accounts DROP CONSTRAINT admin_accounts_community_permissions_check,
    ADD CONSTRAINT admin_accounts_community_permissions_check CHECK (
        jsonb_typeof(community_permissions) = 'array' AND
        community_permissions <@ '["guide_recommendations","banner_configuration","activity_configuration","task_box_configuration","task_box_history","share_configuration","share_history"]'::jsonb
    );
ALTER TABLE public.collection_configuration_actions
    DROP CONSTRAINT collection_configuration_actions_target_kind_check,
    ADD CONSTRAINT collection_configuration_actions_target_kind_check
        CHECK (target_kind IN ('event', 'banner', 'asset', 'hero', 'share_config'));
COMMENT ON COLUMN public.collection_configuration_actions.target_kind IS '活动、轮播、轮播素材、固定首图或分享配置';
CREATE INDEX collection_share_action_history_idx ON public.collection_configuration_actions
    (target_id, changed_at DESC, id DESC) WHERE target_kind = 'share_config';

CREATE TABLE public.share_config_releases (
    revision bigint PRIMARY KEY CHECK (revision > 0),
    schema_version integer NOT NULL CHECK (schema_version = 1),
    config jsonb NOT NULL,
    image_asset_id text GENERATED ALWAYS AS (config #>> '{hero,image_asset_id}') STORED
        REFERENCES public.community_banner_asset_images(id),
    published_at timestamptz NOT NULL,
    action_id uuid NOT NULL UNIQUE REFERENCES public.collection_configuration_actions(id),
    source_revision bigint REFERENCES public.share_config_releases(revision) CHECK (source_revision < revision),
    CHECK ((jsonb_typeof(config) = 'object' AND jsonb_array_length(config->'sections') = 4 AND
        (config->'hero' IN ('{"builtin":"pond"}'::jsonb, '{"builtin":"pavilion"}'::jsonb) OR
            (btrim(image_asset_id) <> '' AND config->'hero' = jsonb_build_object('image_asset_id',image_asset_id)))) IS TRUE)
);
COMMENT ON TABLE public.share_config_releases IS '分享配置不可变的历次发布和回滚快照';
COMMENT ON COLUMN public.share_config_releases.revision IS '递增发布版号';
COMMENT ON COLUMN public.share_config_releases.schema_version IS '客户端可识别的配置结构版本';
COMMENT ON COLUMN public.share_config_releases.config IS '发布时的完整分享配置';
COMMENT ON COLUMN public.share_config_releases.image_asset_id IS '从发布主图派生的素材版本';
COMMENT ON COLUMN public.share_config_releases.published_at IS '发布时间';
COMMENT ON COLUMN public.share_config_releases.action_id IS '对应配置操作审计';
COMMENT ON COLUMN public.share_config_releases.source_revision IS '回滚复制的来源版号';

CREATE TABLE public.share_config_state (
    id uuid PRIMARY KEY CHECK (id = '77000000-0000-4000-8000-000000000001'),
    draft jsonb NOT NULL,
    draft_version bigint NOT NULL CHECK (draft_version > 0),
    image_asset_id text GENERATED ALWAYS AS (draft #>> '{hero,image_asset_id}') STORED
        REFERENCES public.community_banner_asset_images(id),
    base_revision bigint REFERENCES public.share_config_releases(revision),
    live_revision bigint REFERENCES public.share_config_releases(revision),
    updated_at timestamptz NOT NULL,
    CHECK (coalesce(base_revision,0) <= coalesce(live_revision,0)),
    CHECK ((jsonb_typeof(draft) = 'object' AND jsonb_array_length(draft->'sections') = 4 AND
        (draft->'hero' IN ('{"builtin":"pond"}'::jsonb, '{"builtin":"pavilion"}'::jsonb) OR
            (btrim(image_asset_id) <> '' AND draft->'hero' = jsonb_build_object('image_asset_id',image_asset_id)))) IS TRUE)
);
COMMENT ON TABLE public.share_config_state IS '唯一分享配置草稿与线上版指针';
COMMENT ON COLUMN public.share_config_state.id IS '固定配置标识';
COMMENT ON COLUMN public.share_config_state.draft IS '尚未发布的完整配置';
COMMENT ON COLUMN public.share_config_state.draft_version IS '草稿并发版本';
COMMENT ON COLUMN public.share_config_state.image_asset_id IS '从草稿主图派生的素材版本';
COMMENT ON COLUMN public.share_config_state.base_revision IS '编辑时的线上版号，空值表示内置版';
COMMENT ON COLUMN public.share_config_state.live_revision IS '当前线上版号，空值表示内置版';
COMMENT ON COLUMN public.share_config_state.updated_at IS '最近提交时间';

INSERT INTO public.share_config_state (id, draft_version, updated_at, draft)
VALUES ('77000000-0000-4000-8000-000000000001', 1, CURRENT_TIMESTAMP, '{
    "slogan":"在校园里，遇见同路人",
    "intro":"找个搭子、说说心事，读一篇同学写的校园攻略。",
    "home_label":"进入鲤愿池",
    "hero":{"builtin":"pond"},
    "native_title":"鲤愿池 · 在校园里，遇见同路人",
    "native_cover":"hero",
    "sections":[
        {"key":"wish","enabled":true,"description":"找搭子、发心愿，回应同学的期待"},
        {"key":"whisper","enabled":true,"description":"说说心事，给彼此一个抱抱"},
        {"key":"guide","enabled":true,"description":"看同学整理的生活与学习经验"},
        {"key":"story","enabled":true,"description":"读一读心愿实现后的故事"}
    ],
    "posters":{"brand":true,"wish":true,"story":true,"whisper":true,"box":true,"guide":true},
    "excerpts":{"wish":false,"story":false}
}');

ALTER TABLE public.share_config_state ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.share_config_state FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.share_config_state USING (true) WITH CHECK (true);
ALTER TABLE public.share_config_releases ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.share_config_releases FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.share_config_releases USING (true) WITH CHECK (true);
REVOKE ALL ON public.share_config_state, public.share_config_releases FROM PUBLIC, CURRENT_USER;
GRANT SELECT, UPDATE ON public.share_config_state TO CURRENT_USER;
GRANT SELECT, INSERT ON public.share_config_releases TO CURRENT_USER;
-- 外键参照检查需对发布表执行 FOR KEY SHARE。只给生成列的锁权限，任何业务字段仍不可更新。
GRANT UPDATE (image_asset_id) ON public.share_config_releases TO CURRENT_USER;
