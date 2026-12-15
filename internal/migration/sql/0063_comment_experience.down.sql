DROP FUNCTION public.clear_held_wish_comment(bytea,uuid,jsonb);
CREATE OR REPLACE FUNCTION public.clear_held_whisper_comment(p_token bytea, p_id uuid, p_versions jsonb) RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public'
    AS $$
DECLARE actor uuid;
BEGIN
 SELECT a.id INTO actor FROM public.sessions s JOIN public.accounts a ON a.id=s.account_id
 WHERE s.token_hash=p_token AND s.subject_kind='student' AND s.revoked_at IS NULL AND s.expires_at>clock_timestamp()
 AND s.auth_epoch=a.auth_epoch AND a.lifecycle='active';
 IF actor IS NULL OR NOT EXISTS(SELECT 1 FROM public.whisper_comments c WHERE c.id=p_id AND c.author_id=actor
 AND (c.post_id IS NULL OR EXISTS(SELECT 1 FROM public.privacy_holds h WHERE h.target_kind='whisper_comment' AND h.target_id=c.id AND h.status='active')))
 THEN RAISE EXCEPTION '当前会话不可清理此评论' USING ERRCODE='42501'; END IF;
 IF jsonb_typeof(p_versions)<>'array' OR jsonb_array_length(p_versions)<>(SELECT count(*) FROM public.whisper_comment_versions WHERE comment_id=p_id)
 OR EXISTS(SELECT 1 FROM jsonb_array_elements(p_versions) x WHERE jsonb_typeof(x->'body_cipher')<>'object' OR jsonb_typeof(x->'identity_cipher')<>'object')
 THEN RAISE EXCEPTION '清理信封无效'; END IF;
 UPDATE public.whisper_comment_versions v SET body_cipher=x.body_cipher,identity_cipher=x.identity_cipher,nickname_version=NULL,
 candidate_cipher=NULL,public_body=NULL,public_identity=NULL,review_result_cipher=NULL
 FROM jsonb_to_recordset(p_versions) AS x(content_version bigint,body_cipher jsonb,identity_cipher jsonb)
 WHERE v.comment_id=p_id AND v.content_version=x.content_version;
 DELETE FROM public.moderation_scans WHERE task_id IN (SELECT t.id FROM public.moderation_tasks t JOIN public.content_registry r ON r.id=t.content_id WHERE r.kind='whisper_comment' AND r.entity_id=p_id);
 UPDATE public.moderation_tasks SET reason=CASE WHEN decision='rejected' THEN '普通副本已清理' ELSE NULL END,revision_suggestion=NULL
 WHERE content_id IN (SELECT id FROM public.content_registry WHERE kind='whisper_comment' AND entity_id=p_id);
 UPDATE public.whisper_comments SET recovery_cipher=NULL WHERE id=p_id;
END $$;
COMMENT ON FUNCTION public.clear_held_whisper_comment(p_token bytea, p_id uuid, p_versions jsonb) IS '经有效会话仅清除本人受隐私保护评论的普通密文和审核片段，不解除屏障或改变审核决定';
ALTER TABLE public.wish_comment_versions DROP CONSTRAINT wish_comment_identity_shape;
ALTER TABLE public.wish_comment_versions DROP COLUMN comment_experience;
ALTER TABLE public.whisper_comment_versions DROP COLUMN comment_experience;
ALTER TABLE public.community_guide_comments DROP COLUMN comment_experience;
ALTER TABLE public.wish_comment_versions DROP COLUMN identity_mode;
ALTER TABLE public.wish_comment_versions DROP COLUMN identity_cipher;
ALTER TABLE public.wish_comment_versions DROP COLUMN dictionary_version;
ALTER TABLE public.wish_comment_versions DROP COLUMN nickname_version;
ALTER TABLE public.wish_comment_versions DROP COLUMN public_identity;
DROP TABLE public.comment_seals;
