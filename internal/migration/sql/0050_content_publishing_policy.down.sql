DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.content_publishing_policy_actions) OR
       EXISTS (SELECT 1 FROM public.whisper_post_versions WHERE verification_waiver_version IS NOT NULL) OR
       EXISTS (SELECT 1 FROM public.wish_versions WHERE verification_waiver_version IS NOT NULL) OR
       EXISTS (SELECT 1 FROM public.whisper_comment_versions WHERE verification_waiver_version IS NOT NULL) OR
       EXISTS (SELECT 1 FROM public.wish_comment_versions WHERE verification_waiver_version IS NOT NULL) THEN
        RAISE EXCEPTION '发布认证策略已有业务数据，不能移除策略、内容放行依据或审计';
    END IF;
END $$;

CREATE OR REPLACE FUNCTION public.whisper_public_report_body(source_kind text, source_id uuid) RETURNS TABLE(body text)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public'
    AS $$
 WITH visible AS (
 SELECT c.id,c.kind,c.entity_id,c.author_id,c.content_version FROM public.content_registry c JOIN public.accounts a ON a.id=c.author_id
 WHERE c.kind=source_kind AND c.entity_id=source_id AND c.kind IN ('whisper_post','whisper_comment') AND a.lifecycle='active' AND (c.kind='whisper_comment' OR a.verification='verified')
 AND c.status='approved' AND c.school_detection_state='completed'
 AND NOT EXISTS(SELECT 1 FROM public.penalties p WHERE p.account_id=a.id AND p.revoked_at IS NULL AND p.action_kind IN ('mute','ban') AND p.starts_at<=clock_timestamp() AND (p.ends_at IS NULL OR p.ends_at>clock_timestamp()))
 AND NOT EXISTS(SELECT 1 FROM public.content_restrictions x JOIN public.content_registry cr ON cr.id=x.content_id WHERE x.active AND cr.kind=c.kind AND cr.entity_id=c.entity_id)
 AND NOT EXISTS(SELECT 1 FROM public.privacy_holds h WHERE h.target_kind=c.kind AND h.target_id=c.entity_id AND h.status='active')
 )
 SELECT v.public_body FROM visible c JOIN public.whisper_posts p ON c.kind='whisper_post' AND p.id=c.entity_id AND p.current_content_version=c.content_version JOIN public.whisper_post_versions v ON v.content_registry_id=c.id
 WHERE p.lifecycle='active' AND p.publish_intent AND p.published_content_version=c.content_version AND v.review_state='approved' AND v.public_body IS NOT NULL
 AND (v.nickname_version IS NULL OR EXISTS(SELECT 1 FROM public.whisper_nickname_versions n WHERE n.account_id=p.owner_id AND n.nickname_version=v.nickname_version AND n.review_state='approved' AND n.revoked_at IS NULL AND NOT EXISTS(SELECT 1 FROM public.content_restrictions x WHERE x.content_id=n.content_registry_id AND x.active)))
 UNION ALL
 SELECT v.public_body FROM visible c JOIN public.whisper_comments p ON c.kind='whisper_comment' AND p.id=c.entity_id AND p.content_version=c.content_version JOIN public.whisper_comment_versions v ON v.content_registry_id=c.id JOIN public.whisper_posts parent ON parent.id=p.post_id JOIN public.accounts pa ON pa.id=parent.owner_id JOIN public.whisper_post_versions pv ON pv.post_id=parent.id AND pv.content_version=parent.current_content_version
 WHERE p.lifecycle='active' AND p.review_state='approved' AND v.public_body IS NOT NULL AND parent.lifecycle='active' AND parent.publish_intent AND parent.published_content_version=parent.current_content_version AND parent.current_content_version=p.parent_content_version AND pv.review_state='approved' AND pv.public_body IS NOT NULL AND pa.lifecycle='active' AND pa.verification='verified'
 AND NOT EXISTS(SELECT 1 FROM public.penalties pn WHERE pn.account_id=pa.id AND pn.revoked_at IS NULL AND pn.action_kind IN ('mute','ban') AND pn.starts_at<=clock_timestamp() AND (pn.ends_at IS NULL OR pn.ends_at>clock_timestamp()))
 AND (pv.nickname_version IS NULL OR EXISTS(SELECT 1 FROM public.whisper_nickname_versions n WHERE n.account_id=pa.id AND n.nickname_version=pv.nickname_version AND n.review_state='approved' AND n.revoked_at IS NULL AND NOT EXISTS(SELECT 1 FROM public.content_restrictions x WHERE x.content_id=n.content_registry_id AND x.active)))
 AND (v.nickname_version IS NULL OR EXISTS(SELECT 1 FROM public.whisper_nickname_versions n WHERE n.account_id=p.author_id AND n.nickname_version=v.nickname_version AND n.review_state='approved' AND n.revoked_at IS NULL AND NOT EXISTS(SELECT 1 FROM public.content_restrictions x WHERE x.content_id=n.content_registry_id AND x.active)))
 AND NOT EXISTS(SELECT 1 FROM public.content_restrictions x JOIN public.content_registry cr ON cr.id=x.content_id WHERE x.active AND cr.kind='whisper_post' AND cr.entity_id=parent.id)
 AND NOT EXISTS(SELECT 1 FROM public.privacy_holds h WHERE h.target_kind='whisper_post' AND h.target_id=parent.id AND h.status='active')
$$;
COMMENT ON FUNCTION public.whisper_public_report_body(source_kind text, source_id uuid) IS '举报所需当前公开正文最小投影，拒绝匿名身份及私密来源';

ALTER TABLE public.command_receipts DROP COLUMN admitted_unverified;
ALTER TABLE public.wish_versions DROP COLUMN verification_waiver_version;
ALTER TABLE public.whisper_post_versions DROP COLUMN verification_waiver_version;
ALTER TABLE public.wish_comment_versions DROP COLUMN verification_waiver_version;
ALTER TABLE public.whisper_comment_versions DROP COLUMN verification_waiver_version;

DROP TABLE public.content_publishing_policy_actions;
DROP TABLE public.content_publishing_policy;
