CREATE TABLE public.resource_submission_qr (
    id uuid PRIMARY KEY CHECK (id = '3d51c3ae-6d50-4650-bb60-3fc5a2763740'::uuid),
    version bigint NOT NULL CHECK (version BETWEEN 1 AND 9007199254740991),
    png bytea NOT NULL CHECK (octet_length(png) BETWEEN 8 AND 2097152 AND substring(png FOR 8) = decode('89504e470d0a1a0a','hex'))
);
COMMENT ON TABLE public.resource_submission_qr IS '资料投稿入口当前生效的二维码，未配置时无记录';
COMMENT ON COLUMN public.resource_submission_qr.id IS '投稿入口的固定标识，关联资料操作审计';
COMMENT ON COLUMN public.resource_submission_qr.version IS '发布版本，每次更换递增';
COMMENT ON COLUMN public.resource_submission_qr.png IS '通过格式与像素校验并移除元数据的 PNG 图片';
