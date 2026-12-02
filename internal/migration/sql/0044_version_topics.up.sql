-- 独立话题随内容版本保存。旧版本不回写原稿，NULL 与作者显式清空的 [] 分开。
ALTER TABLE public.wish_versions
    ADD COLUMN topics_cipher jsonb,
    ADD COLUMN public_topics jsonb CHECK (jsonb_typeof(public_topics)='array'),
    ADD COLUMN public_title_topics jsonb CHECK (jsonb_typeof(public_title_topics)='array');
COMMENT ON COLUMN public.wish_versions.topics_cipher IS '按本内容版本加密的独立话题及标题来源';
COMMENT ON COLUMN public.wish_versions.public_topics IS '当前版本审核通过的话题原始拼写和顺序';
COMMENT ON COLUMN public.wish_versions.public_title_topics IS '已审话题中来自标题的有序子集';
ALTER TABLE public.story_versions
    ADD COLUMN topics_cipher jsonb,
    ADD COLUMN public_topics jsonb CHECK (jsonb_typeof(public_topics)='array'),
    ADD COLUMN public_title_topics jsonb CHECK (jsonb_typeof(public_title_topics)='array');
COMMENT ON COLUMN public.story_versions.topics_cipher IS '按本内容版本加密的独立话题及标题来源';
COMMENT ON COLUMN public.story_versions.public_topics IS '当前版本审核通过的话题原始拼写和顺序';
COMMENT ON COLUMN public.story_versions.public_title_topics IS '已审话题中来自标题的有序子集';
ALTER TABLE public.whisper_post_versions
    ADD COLUMN topics_cipher jsonb,
    ADD COLUMN public_topics jsonb CHECK (jsonb_typeof(public_topics)='array'),
    ADD COLUMN public_title_topics jsonb CHECK (jsonb_typeof(public_title_topics)='array');
COMMENT ON COLUMN public.whisper_post_versions.topics_cipher IS '按本内容版本加密的独立话题及标题来源';
COMMENT ON COLUMN public.whisper_post_versions.public_topics IS '当前版本审核通过的话题原始拼写和顺序';
COMMENT ON COLUMN public.whisper_post_versions.public_title_topics IS '已审话题中来自标题的有序子集';

CREATE FUNCTION public.version_topic_words(topics jsonb, legacy text) RETURNS SETOF text
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT DISTINCT key FROM public.content_hashtag_words(CASE WHEN topics IS NULL THEN legacy ELSE
       (SELECT string_agg(value,' ') FROM jsonb_array_elements_text(topics)) END) key
$$;
CREATE FUNCTION public.clear_unpublished_topics() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.public_body IS NULL THEN
        NEW.public_topics := NULL;
        NEW.public_title_topics := NULL;
    END IF;
    -- 清理流程替换旧版正文密文时一并销毁该版的私有话题，避免从本人投影恢复。
    IF TG_OP='UPDATE' AND NEW.body_cipher IS DISTINCT FROM OLD.body_cipher AND NEW.topics_cipher IS NOT DISTINCT FROM OLD.topics_cipher THEN
        NEW.topics_cipher := NULL;
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER clear_unpublished_topics BEFORE INSERT OR UPDATE ON public.wish_versions FOR EACH ROW EXECUTE FUNCTION public.clear_unpublished_topics();
CREATE TRIGGER clear_unpublished_topics BEFORE INSERT OR UPDATE ON public.story_versions FOR EACH ROW EXECUTE FUNCTION public.clear_unpublished_topics();
CREATE TRIGGER clear_unpublished_topics BEFORE INSERT OR UPDATE ON public.whisper_post_versions FOR EACH ROW EXECUTE FUNCTION public.clear_unpublished_topics();
CREATE OR REPLACE FUNCTION public.refresh_content_hashtags(family_name text, target uuid) RETURNS void
LANGUAGE plpgsql AS $function$
BEGIN
    IF family_name = 'whisper' THEN
        DELETE FROM public.content_hashtags WHERE target_id=target AND kind='whisper';
        INSERT INTO public.content_hashtags
        SELECT key, 'whisper', p.id, v.content_version, v.content_version, p.published_at
        FROM public.whisper_posts p JOIN public.whisper_post_versions v
          ON v.post_id=p.id AND v.content_version=p.published_content_version
        CROSS JOIN LATERAL public.version_topic_words(v.public_topics,concat_ws(' ',v.public_title,v.public_body)) key
        WHERE p.id=target AND p.lifecycle='active' AND p.review_state='approved' AND p.publish_intent
          AND p.current_content_version=v.content_version AND v.review_state='approved'
          AND p.published_at IS NOT NULL AND v.public_body IS NOT NULL;
    ELSE
        DELETE FROM public.content_hashtags WHERE target_id=target AND kind IN ('wish','story');
        INSERT INTO public.content_hashtags
        SELECT key, t.kind, target, t.content_version, t.title_version, t.published_at
        FROM (
            SELECT 'wish' AS kind,v.content_version,v.content_version AS title_version,
                   w.published_at,v.public_topics,v.public_title,v.public_body,NULL::jsonb AS inherited
            FROM public.wishes w JOIN public.wish_versions v ON v.wish_id=w.id AND v.content_version=w.current_content_version
            WHERE w.id=target AND w.state='published' AND w.draft_deleted_at IS NULL
              AND v.moderation_status='approved' AND w.published_at IS NOT NULL AND v.public_body IS NOT NULL
            UNION ALL
            SELECT 'story',s.story_version,v.content_version,s.published_at,s.public_topics,NULL,s.public_body,
                   CASE WHEN v.moderation_status='approved' AND v.public_body IS NOT NULL THEN
                       CASE WHEN v.public_topics IS NULL
                           THEN to_jsonb(ARRAY(SELECT '#'||k FROM public.content_hashtag_words(v.public_title) k))
                           ELSE v.public_title_topics END END
            FROM public.wishes w JOIN public.wish_versions v ON v.wish_id=w.id AND v.content_version=w.current_content_version
            JOIN public.story_versions s ON s.wish_id=w.id AND s.story_version=w.current_story_version
            WHERE w.id=target AND w.state='fulfilled' AND w.draft_deleted_at IS NULL
              AND s.moderation_status='approved' AND s.published_at IS NOT NULL AND s.public_body IS NOT NULL
        ) t CROSS JOIN LATERAL (
            SELECT k AS key FROM public.version_topic_words(t.public_topics,CASE WHEN t.kind='wish' THEN concat_ws(' ',t.public_title,t.public_body) ELSE t.public_body END) k
            UNION SELECT k FROM public.version_topic_words(t.inherited,'') k
        ) keys;
    END IF;
    DELETE FROM public.content_hashtag_backfill WHERE family=family_name AND target_id=target;
END
$function$;

DROP TRIGGER wish_version_hashtags ON public.wish_versions;
CREATE TRIGGER wish_version_hashtags AFTER INSERT OR DELETE OR UPDATE OF moderation_status,public_title,public_body,public_topics,public_title_topics
    ON public.wish_versions FOR EACH ROW EXECUTE FUNCTION public.sync_content_hashtags('wish','wish_id');
DROP TRIGGER story_version_hashtags ON public.story_versions;
CREATE TRIGGER story_version_hashtags AFTER INSERT OR DELETE OR UPDATE OF moderation_status,published_at,public_body,public_topics,public_title_topics
    ON public.story_versions FOR EACH ROW EXECUTE FUNCTION public.sync_content_hashtags('wish','wish_id');
DROP TRIGGER whisper_version_hashtags ON public.whisper_post_versions;
CREATE TRIGGER whisper_version_hashtags AFTER INSERT OR DELETE OR UPDATE OF review_state,public_title,public_body,public_topics,public_title_topics
    ON public.whisper_post_versions FOR EACH ROW EXECUTE FUNCTION public.sync_content_hashtags('whisper','post_id');
