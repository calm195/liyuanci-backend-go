CREATE TABLE public.whisper_images (
 id uuid PRIMARY KEY,
 owner_id uuid REFERENCES public.accounts(id) ON DELETE SET NULL,
 object_key text NOT NULL UNIQUE CHECK (object_key = 'whisper-images/' || id::text),
 object_version text NOT NULL DEFAULT '',
 byte_size bigint NOT NULL CHECK (byte_size BETWEEN 1 AND 4194304),
 width integer NOT NULL CHECK (width > 20),
 height integer NOT NULL CHECK (height > 20),
 scan_state text NOT NULL DEFAULT 'pending' CHECK (scan_state IN ('pending','approved','rejected')),
 upload_cipher jsonb,
 upload_until timestamptz,
 removable_after timestamptz NOT NULL,
 cleanup_started_at timestamptz,
 installed_at timestamptz,
 removed_at timestamptz
);
COMMENT ON TABLE public.whisper_images IS '悄悄话图片私有加密对象及可恢复上传和清理状态';
COMMENT ON COLUMN public.whisper_images.id IS '图片随机标识';
COMMENT ON COLUMN public.whisper_images.owner_id IS '上传账号，注销后清空并保留对象清理引用';
COMMENT ON COLUMN public.whisper_images.object_key IS '独立悄悄话图片命名空间对象键';
COMMENT ON COLUMN public.whisper_images.object_version IS '私有密文对象完整性版本';
COMMENT ON COLUMN public.whisper_images.byte_size IS '规范化PNG明文字节数';
COMMENT ON COLUMN public.whisper_images.width IS '规范化图片像素宽度';
COMMENT ON COLUMN public.whisper_images.height IS '规范化图片像素高度';
COMMENT ON COLUMN public.whisper_images.scan_state IS '图片安全扫描状态';
COMMENT ON COLUMN public.whisper_images.upload_cipher IS '待上传的稳定密文，完成后清空';
COMMENT ON COLUMN public.whisper_images.upload_until IS '外部上传排他预约期限';
COMMENT ON COLUMN public.whisper_images.removable_after IS '未引用图片允许清理的最早时间';
COMMENT ON COLUMN public.whisper_images.cleanup_started_at IS '对象已被清理器认领，禁止重新引用';
COMMENT ON COLUMN public.whisper_images.installed_at IS '审核及上传完成时间';
COMMENT ON COLUMN public.whisper_images.removed_at IS '外部对象删除确认时间';
CREATE INDEX whisper_images_cleanup ON public.whisper_images(removable_after,id) WHERE removed_at IS NULL;
CREATE INDEX whisper_images_owner ON public.whisper_images(owner_id,id);
CREATE TABLE public.whisper_version_images (
 post_id uuid NOT NULL,
 content_version bigint NOT NULL,
 image_id uuid NOT NULL REFERENCES public.whisper_images(id),
 position smallint NOT NULL CHECK (position BETWEEN 0 AND 2),
 PRIMARY KEY(post_id,content_version,image_id),
 UNIQUE(post_id,content_version,position),
 FOREIGN KEY(post_id,content_version) REFERENCES public.whisper_post_versions(post_id,content_version) ON DELETE CASCADE
);
COMMENT ON TABLE public.whisper_version_images IS '悄悄话精确正文版本的有序图片关联，最多三张';
COMMENT ON COLUMN public.whisper_version_images.post_id IS '所属悄悄话';
COMMENT ON COLUMN public.whisper_version_images.content_version IS '所属精确正文版本';
COMMENT ON COLUMN public.whisper_version_images.image_id IS '已审核的本人图片';
COMMENT ON COLUMN public.whisper_version_images.position IS '展示顺序，零至二';
CREATE INDEX whisper_version_images_image ON public.whisper_version_images(image_id);
ALTER TABLE public.whisper_images ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.whisper_images FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.whisper_images USING (true) WITH CHECK (true);
ALTER TABLE public.whisper_version_images ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.whisper_version_images FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.whisper_version_images USING (true) WITH CHECK (true);
REVOKE ALL ON public.whisper_images, public.whisper_version_images FROM PUBLIC;
