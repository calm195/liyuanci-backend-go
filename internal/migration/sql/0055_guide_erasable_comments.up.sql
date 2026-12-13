ALTER TABLE public.community_guide_comments
    ALTER COLUMN author_id DROP NOT NULL,
    ADD CONSTRAINT community_guide_comments_erased_author_check
        CHECK (author_id IS NOT NULL OR (root_id IS NULL AND status = 'withdrawn' AND body = '' AND reason = ''));
COMMENT ON COLUMN public.community_guide_comments.author_id IS '发言账号，注销后保留楼内回复时根楼匿名占位';
CREATE INDEX community_guide_comments_author_idx
    ON public.community_guide_comments (author_id,guide_id) WHERE author_id IS NOT NULL;
CREATE INDEX community_guide_likes_account_idx ON public.community_guide_likes (account_id,guide_id);
CREATE INDEX community_guide_images_owner_idx ON public.community_guide_images (owner_id);
CREATE INDEX content_favorites_guide_target_idx
    ON public.content_favorites (target_id,created_at) WHERE target_kind='guide';
