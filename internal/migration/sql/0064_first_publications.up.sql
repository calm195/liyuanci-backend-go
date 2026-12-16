ALTER TABLE public.whisper_posts ADD COLUMN first_published_at timestamptz;
COMMENT ON COLUMN public.whisper_posts.first_published_at IS '主帖首次实际公开时间，未知保持空，不随撤回和再发布清除';
ALTER TABLE public.resource_materials ADD COLUMN first_published_at timestamptz;
COMMENT ON COLUMN public.resource_materials.first_published_at IS '资料首次成功上架时间，未知保持空，不随下架清除';
