CREATE OR REPLACE FUNCTION public.refresh_content_hashtags(family_name text, target uuid) RETURNS void
LANGUAGE plpgsql AS $function$
BEGIN
    IF family_name = 'whisper' THEN
        DELETE FROM public.content_hashtags WHERE target_id=target AND kind='whisper';
        INSERT INTO public.content_hashtags
        SELECT key, 'whisper', p.id, v.content_version, v.content_version, p.published_at
        FROM public.whisper_posts p JOIN public.whisper_post_versions v
          ON v.post_id=p.id AND v.content_version=p.published_content_version
        CROSS JOIN LATERAL public.content_hashtag_words(concat_ws(' ',v.public_title,v.public_body)) key
        WHERE p.id=target AND p.lifecycle='active' AND p.review_state='approved' AND p.publish_intent
          AND p.current_content_version=v.content_version AND v.review_state='approved'
          AND p.published_at IS NOT NULL AND v.public_body IS NOT NULL;
    ELSE
        DELETE FROM public.content_hashtags WHERE target_id=target AND kind IN ('wish','story');
        INSERT INTO public.content_hashtags
        SELECT key, t.kind, target, t.content_version, t.title_version, t.published_at
        FROM (
            SELECT 'wish' AS kind,v.content_version,v.content_version AS title_version,
                   w.published_at,v.public_title,v.public_body
            FROM public.wishes w JOIN public.wish_versions v ON v.wish_id=w.id AND v.content_version=w.current_content_version
            WHERE w.id=target AND w.state='published' AND w.draft_deleted_at IS NULL
              AND v.moderation_status='approved' AND w.published_at IS NOT NULL AND v.public_body IS NOT NULL
            UNION ALL
            SELECT 'story',s.story_version,v.content_version,s.published_at,v.public_title,s.public_body
            FROM public.wishes w JOIN public.wish_versions v ON v.wish_id=w.id AND v.content_version=w.current_content_version
            JOIN public.story_versions s ON s.wish_id=w.id AND s.story_version=w.current_story_version
            WHERE w.id=target AND w.state='fulfilled' AND w.draft_deleted_at IS NULL
              AND s.moderation_status='approved' AND s.published_at IS NOT NULL AND s.public_body IS NOT NULL
        ) t CROSS JOIN LATERAL public.content_hashtag_words(concat_ws(' ',t.public_title,t.public_body)) key;
    END IF;
    DELETE FROM public.content_hashtag_backfill WHERE family=family_name AND target_id=target;
END
$function$;

DROP TRIGGER wish_version_hashtags ON public.wish_versions;
CREATE TRIGGER wish_version_hashtags AFTER INSERT OR DELETE OR UPDATE OF moderation_status,public_title,public_body
    ON public.wish_versions FOR EACH ROW EXECUTE FUNCTION public.sync_content_hashtags('wish','wish_id');
DROP TRIGGER story_version_hashtags ON public.story_versions;
CREATE TRIGGER story_version_hashtags AFTER INSERT OR DELETE OR UPDATE OF moderation_status,published_at,public_body
    ON public.story_versions FOR EACH ROW EXECUTE FUNCTION public.sync_content_hashtags('wish','wish_id');
DROP TRIGGER whisper_version_hashtags ON public.whisper_post_versions;
CREATE TRIGGER whisper_version_hashtags AFTER INSERT OR DELETE OR UPDATE OF review_state,public_title,public_body
    ON public.whisper_post_versions FOR EACH ROW EXECUTE FUNCTION public.sync_content_hashtags('whisper','post_id');
DROP TRIGGER clear_unpublished_topics ON public.wish_versions;
DROP TRIGGER clear_unpublished_topics ON public.story_versions;
DROP TRIGGER clear_unpublished_topics ON public.whisper_post_versions;
DROP FUNCTION public.clear_unpublished_topics();
DROP FUNCTION public.version_topic_words(jsonb,text);
ALTER TABLE public.wish_versions DROP COLUMN topics_cipher,DROP COLUMN public_topics,DROP COLUMN public_title_topics;
ALTER TABLE public.story_versions DROP COLUMN topics_cipher,DROP COLUMN public_topics,DROP COLUMN public_title_topics;
ALTER TABLE public.whisper_post_versions DROP COLUMN topics_cipher,DROP COLUMN public_topics,DROP COLUMN public_title_topics;
INSERT INTO public.content_hashtag_backfill
SELECT 'wish',id FROM public.wishes WHERE state IN ('published','fulfilled') AND draft_deleted_at IS NULL
UNION ALL SELECT 'whisper',id FROM public.whisper_posts WHERE published_content_version IS NOT NULL AND lifecycle='active'
ON CONFLICT DO NOTHING;
