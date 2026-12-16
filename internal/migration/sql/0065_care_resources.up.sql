CREATE TABLE public.care_resource_versions (
    version bigint PRIMARY KEY CHECK (version BETWEEN 1 AND 9007199254740991),
    resource jsonb NOT NULL CHECK (jsonb_typeof(resource)='object'),
    actor_id uuid NOT NULL,
    key_hash bytea NOT NULL,
    body_hash bytea NOT NULL,
    published_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(actor_id,key_hash)
);
COMMENT ON TABLE public.care_resource_versions IS '关怀资料不可变发布记录，最大已提交版本生效';
COMMENT ON COLUMN public.care_resource_versions.version IS '公共目录与新关怀卡共用版本';
COMMENT ON COLUMN public.care_resource_versions.resource IS '已核验渠道与卡片文案快照';
COMMENT ON COLUMN public.care_resource_versions.actor_id IS '发布管理员标识';
COMMENT ON COLUMN public.care_resource_versions.key_hash IS '发布命令幂等键摘要';
COMMENT ON COLUMN public.care_resource_versions.body_hash IS '提交内容与期望版本摘要';
COMMENT ON COLUMN public.care_resource_versions.published_at IS '发布时间';
