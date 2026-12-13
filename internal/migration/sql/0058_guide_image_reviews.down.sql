DROP INDEX public.guide_image_review_trace_idx;

ALTER TABLE public.community_guide_images
    DROP COLUMN review_started_at,
    DROP COLUMN review_trace,
    DROP COLUMN review_attempt;
