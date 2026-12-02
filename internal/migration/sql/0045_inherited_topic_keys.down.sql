-- 还原上个版本的继承词解析函数。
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

-- 仅复核仍在继承旧版标题的故事。正文、原始审核记录及公开状态保持原值。
INSERT INTO public.content_hashtag_backfill(family,target_id)
SELECT 'wish',w.id FROM public.wishes w JOIN public.wish_versions v
ON v.wish_id=w.id AND v.content_version=w.current_content_version
WHERE w.state='fulfilled' AND w.current_story_version>0 AND v.public_topics IS NULL
  AND (strpos(v.public_title,'#')>0 OR strpos(v.public_title,'＃')>0)
ON CONFLICT DO NOTHING;
