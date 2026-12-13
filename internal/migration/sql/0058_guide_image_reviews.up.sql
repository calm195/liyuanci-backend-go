ALTER TABLE public.community_guide_images
    ADD COLUMN review_attempt uuid,
    ADD COLUMN review_trace text,
    ADD COLUMN review_started_at timestamptz;

COMMENT ON COLUMN public.community_guide_images.review_attempt IS '当前图片审核预约标识';
COMMENT ON COLUMN public.community_guide_images.review_trace IS '当前微信图片审核任务追踪号';
COMMENT ON COLUMN public.community_guide_images.review_started_at IS '当前图片审核预约时间';

CREATE UNIQUE INDEX guide_image_review_trace_idx ON public.community_guide_images (review_trace)
    WHERE review_trace IS NOT NULL;
