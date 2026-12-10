-- 如有新格式引用，必须先用离线映射回退，再移除数据库字段。
ALTER TABLE public.resource_submission_qr
    ALTER COLUMN png SET NOT NULL,
    DROP CONSTRAINT resource_submission_qr_storage_check,
    DROP COLUMN object_key,
    DROP COLUMN object_version;
COMMENT ON COLUMN public.resource_submission_qr.png IS '通过格式与像素校验并移除元数据的 PNG 图片';

ALTER TABLE public.random_profile_images
    ALTER COLUMN png SET NOT NULL,
    DROP CONSTRAINT random_profile_images_storage_check,
    DROP COLUMN object_key,
    DROP COLUMN object_version;
COMMENT ON COLUMN public.random_profile_images.png IS '已检查并规范化的PNG展示图';

ALTER TABLE public.whisper_images
    DROP CONSTRAINT whisper_images_object_key_check,
    ADD CONSTRAINT whisper_images_check CHECK (object_key = 'whisper-images/' || id::text),
    DROP COLUMN thumbnail_version,
    DROP COLUMN preview_version;
COMMENT ON TABLE public.whisper_images IS '悄悄话图片私有加密对象及可恢复上传和清理状态';
COMMENT ON COLUMN public.whisper_images.object_version IS '私有密文对象完整性版本';

ALTER TABLE public.wish_images
    DROP CONSTRAINT wish_images_object_key_check,
    ADD CONSTRAINT wish_images_check CHECK (object_key = 'wish-images/' || id::text),
    DROP COLUMN thumbnail_version,
    DROP COLUMN preview_version;
COMMENT ON TABLE public.wish_images IS '心愿图片私有加密对象及可恢复上传和清理状态';
COMMENT ON COLUMN public.wish_images.object_version IS '私有密文对象完整性版本';
