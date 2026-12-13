DROP INDEX public.content_favorites_guide_target_idx;
DROP INDEX public.community_guide_images_owner_idx;
DROP INDEX public.community_guide_likes_account_idx;
DROP INDEX public.community_guide_comments_author_idx;
ALTER TABLE public.community_guide_comments
    DROP CONSTRAINT community_guide_comments_erased_author_check,
    ALTER COLUMN author_id SET NOT NULL;
COMMENT ON COLUMN public.community_guide_comments.author_id IS '发言账号';
