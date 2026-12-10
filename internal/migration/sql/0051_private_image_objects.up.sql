ALTER TABLE public.wish_images
    DROP CONSTRAINT wish_images_check,
    ADD COLUMN thumbnail_version text NOT NULL DEFAULT '',
    ADD COLUMN preview_version text NOT NULL DEFAULT '';
ALTER TABLE public.wish_images ADD CONSTRAINT wish_images_object_key_check CHECK (
    (object_key = 'wish-images/' || id::text AND thumbnail_version = '' AND preview_version = '')
    OR (object_key = 'wish-images/' || id::text || '/original' AND upload_cipher IS NULL AND
        (installed_at IS NULL OR (object_version <> '' AND thumbnail_version <> '' AND preview_version <> '')))
);
COMMENT ON TABLE public.wish_images IS '心愿私有图片对象引用及上传和回收状态';
COMMENT ON COLUMN public.wish_images.object_version IS '原图对象字节的完整性摘要';
COMMENT ON COLUMN public.wish_images.thumbnail_version IS '缩略图对象字节的完整性摘要';
COMMENT ON COLUMN public.wish_images.preview_version IS '预览图对象字节的完整性摘要';

ALTER TABLE public.whisper_images
    DROP CONSTRAINT whisper_images_check,
    ADD COLUMN thumbnail_version text NOT NULL DEFAULT '',
    ADD COLUMN preview_version text NOT NULL DEFAULT '';
ALTER TABLE public.whisper_images ADD CONSTRAINT whisper_images_object_key_check CHECK (
    (object_key = 'whisper-images/' || id::text AND thumbnail_version = '' AND preview_version = '')
    OR (object_key = 'whisper-images/' || id::text || '/original' AND upload_cipher IS NULL AND
        (installed_at IS NULL OR (object_version <> '' AND thumbnail_version <> '' AND preview_version <> '')))
);
COMMENT ON TABLE public.whisper_images IS '悄悄话私有图片对象引用及上传和回收状态';
COMMENT ON COLUMN public.whisper_images.object_version IS '原图对象字节的完整性摘要';
COMMENT ON COLUMN public.whisper_images.thumbnail_version IS '缩略图对象字节的完整性摘要';
COMMENT ON COLUMN public.whisper_images.preview_version IS '预览图对象字节的完整性摘要';

ALTER TABLE public.random_profile_images
    ALTER COLUMN png DROP NOT NULL,
    ADD COLUMN object_key text NOT NULL DEFAULT '',
    ADD COLUMN object_version text NOT NULL DEFAULT '';
ALTER TABLE public.random_profile_images ADD CONSTRAINT random_profile_images_storage_check CHECK (
    (object_key = '' AND object_version = '' AND png IS NOT NULL)
    OR (object_key = 'random-profile-images/' || id::text AND object_version <> '')
);
COMMENT ON COLUMN public.random_profile_images.png IS '切换回退时保留的历史数据库 PNG';
COMMENT ON COLUMN public.random_profile_images.object_key IS '私有 COS 随机头像展示图对象键';
COMMENT ON COLUMN public.random_profile_images.object_version IS '随机头像展示图存储摘要';

ALTER TABLE public.resource_submission_qr
    ALTER COLUMN png DROP NOT NULL,
    ADD COLUMN object_key text NOT NULL DEFAULT '',
    ADD COLUMN object_version text NOT NULL DEFAULT '';
ALTER TABLE public.resource_submission_qr ADD CONSTRAINT resource_submission_qr_storage_check CHECK (
    (object_key = '' AND object_version = '' AND png IS NOT NULL)
    OR (object_key ~ ('^submission-qr/' || version::text || '/[0-9a-f]{64}$') AND object_version <> '')
);
COMMENT ON COLUMN public.resource_submission_qr.png IS '切换回退时保留的历史数据库 PNG';
COMMENT ON COLUMN public.resource_submission_qr.object_key IS '当前版本私有 COS 二维码对象键';
COMMENT ON COLUMN public.resource_submission_qr.object_version IS '二维码存储摘要';
