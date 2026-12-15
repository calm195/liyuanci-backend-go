CREATE TABLE public.comment_seals (
 actor_id uuid NOT NULL REFERENCES public.accounts(id) ON DELETE CASCADE,
 command_kind text NOT NULL,
 key_hash bytea NOT NULL CHECK(octet_length(key_hash)=32),
 request_hash bytea NOT NULL CHECK(octet_length(request_hash)=32),
 PRIMARY KEY(actor_id,command_kind,key_hash)
);
COMMENT ON TABLE public.comment_seals IS '已核实未受理的学生评论请求，禁止迟到写入';
COMMENT ON COLUMN public.comment_seals.actor_id IS '发言账号';
COMMENT ON COLUMN public.comment_seals.command_kind IS '命令作用域';
COMMENT ON COLUMN public.comment_seals.key_hash IS '幂等键摘要';
COMMENT ON COLUMN public.comment_seals.request_hash IS '原始请求摘要';
ALTER TABLE public.wish_comment_versions ADD COLUMN comment_experience boolean NOT NULL DEFAULT false;
COMMENT ON COLUMN public.wish_comment_versions.comment_experience IS '本版启用评论展示新规则';
ALTER TABLE public.whisper_comment_versions ADD COLUMN comment_experience boolean NOT NULL DEFAULT false;
COMMENT ON COLUMN public.whisper_comment_versions.comment_experience IS '本版启用评论展示新规则';
ALTER TABLE public.community_guide_comments ADD COLUMN comment_experience boolean NOT NULL DEFAULT false;
COMMENT ON COLUMN public.community_guide_comments.comment_experience IS '本版启用评论展示新规则';
ALTER TABLE public.wish_comment_versions ADD COLUMN identity_mode text;
COMMENT ON COLUMN public.wish_comment_versions.identity_mode IS '署名档位，旧版和作者补充为空';
ALTER TABLE public.wish_comment_versions ADD COLUMN identity_cipher jsonb;
COMMENT ON COLUMN public.wish_comment_versions.identity_cipher IS '身份快照密文';
ALTER TABLE public.wish_comment_versions ADD COLUMN dictionary_version bigint;
COMMENT ON COLUMN public.wish_comment_versions.dictionary_version IS '受控标签字典版本';
ALTER TABLE public.wish_comment_versions ADD COLUMN nickname_version bigint;
COMMENT ON COLUMN public.wish_comment_versions.nickname_version IS '已审昵称版本';
ALTER TABLE public.wish_comment_versions ADD COLUMN public_identity jsonb;
COMMENT ON COLUMN public.wish_comment_versions.public_identity IS '审核通过的署名快照';
ALTER TABLE public.wish_comment_versions ADD CONSTRAINT wish_comment_identity_shape CHECK(
 (identity_mode IS NULL AND identity_cipher IS NULL AND public_identity IS NULL AND dictionary_version IS NULL AND nickname_version IS NULL)
 OR (identity_mode IS NOT NULL AND identity_cipher IS NOT NULL AND jsonb_typeof(identity_cipher)='object'
 AND (public_body IS NULL)=(public_identity IS NULL)
 AND (public_identity IS NULL OR (public_identity->>'mode') IS NOT DISTINCT FROM identity_mode)
 AND ((identity_mode='semi' AND COALESCE(dictionary_version,0)>0 AND nickname_version IS NULL)
   OR (identity_mode='named' AND dictionary_version IS NULL AND COALESCE(nickname_version,0)>0)
   OR (identity_mode='anonymous' AND dictionary_version IS NULL AND nickname_version IS NULL))));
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
 IF p_versions IS NULL OR jsonb_typeof(p_versions)<>'array' OR jsonb_array_length(p_versions)<>(SELECT count(*) FROM public.whisper_comment_versions WHERE comment_id=p_id)
 OR EXISTS(SELECT 1 FROM jsonb_array_elements(p_versions) x WHERE jsonb_typeof(x->'body_cipher') IS DISTINCT FROM 'object' OR jsonb_typeof(x->'identity_cipher') IS DISTINCT FROM 'object'
 OR NOT EXISTS(SELECT 1 FROM public.whisper_comment_versions v WHERE v.comment_id=p_id AND v.content_version=(x->>'content_version')::bigint))
 OR jsonb_array_length(p_versions)<>(SELECT count(DISTINCT (x->>'content_version')::bigint) FROM jsonb_array_elements(p_versions) x)
 THEN RAISE EXCEPTION '清理信封无效'; END IF;
 UPDATE public.whisper_comment_versions v SET body_cipher=x.body_cipher,identity_cipher=x.identity_cipher,identity_mode='anonymous',dictionary_version=NULL,nickname_version=NULL,
 candidate_cipher=NULL,public_body=NULL,public_identity=NULL,review_result_cipher=NULL
 FROM jsonb_to_recordset(p_versions) AS x(content_version bigint,body_cipher jsonb,identity_cipher jsonb)
 WHERE v.comment_id=p_id AND v.content_version=x.content_version;
 DELETE FROM public.moderation_scans WHERE task_id IN (SELECT t.id FROM public.moderation_tasks t JOIN public.content_registry r ON r.id=t.content_id WHERE r.kind='whisper_comment' AND r.entity_id=p_id);
 UPDATE public.moderation_tasks SET reason=CASE WHEN decision='rejected' THEN '普通副本已清理' ELSE NULL END,revision_suggestion=NULL
 WHERE content_id IN (SELECT id FROM public.content_registry WHERE kind='whisper_comment' AND entity_id=p_id);
 UPDATE public.whisper_comments SET recovery_cipher=NULL WHERE id=p_id;
END $$;
COMMENT ON FUNCTION public.clear_held_whisper_comment(p_token bytea, p_id uuid, p_versions jsonb) IS '经有效会话仅清除本人受隐私保护评论的普通密文和审核片段，不解除屏障或改变审核决定';
CREATE OR REPLACE FUNCTION public.clear_held_wish_comment(p_token bytea, p_id uuid, p_versions jsonb) RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public'
    AS $$
DECLARE actor uuid;
BEGIN
 SELECT a.id INTO actor FROM public.sessions s JOIN public.accounts a ON a.id=s.account_id
 WHERE s.token_hash=p_token AND s.subject_kind='student' AND s.revoked_at IS NULL AND s.expires_at>clock_timestamp()
 AND s.auth_epoch=a.auth_epoch AND a.lifecycle='active';
 IF actor IS NULL OR NOT EXISTS(SELECT 1 FROM public.wish_comments c WHERE c.id=p_id AND c.author_id=actor
 AND (EXISTS(SELECT 1 FROM public.privacy_holds h WHERE h.target_kind='wish_comment' AND h.target_id=c.id AND h.status='active')))
 THEN RAISE EXCEPTION '当前会话不可清理此评论' USING ERRCODE='42501'; END IF;
 IF p_versions IS NULL OR jsonb_typeof(p_versions)<>'array' OR jsonb_array_length(p_versions)<>(SELECT count(*) FROM public.wish_comment_versions WHERE comment_id=p_id)
 OR EXISTS(SELECT 1 FROM jsonb_array_elements(p_versions) x WHERE jsonb_typeof(x->'body_cipher') IS DISTINCT FROM 'object' OR jsonb_typeof(x->'identity_cipher') IS DISTINCT FROM 'object'
 OR NOT EXISTS(SELECT 1 FROM public.wish_comment_versions v WHERE v.comment_id=p_id AND v.content_version=(x->>'content_version')::bigint))
 OR jsonb_array_length(p_versions)<>(SELECT count(DISTINCT (x->>'content_version')::bigint) FROM jsonb_array_elements(p_versions) x)
 THEN RAISE EXCEPTION '清理信封无效'; END IF;
 UPDATE public.wish_comment_versions v SET body_cipher=x.body_cipher,identity_cipher=CASE WHEN v.identity_mode IS NOT NULL THEN x.identity_cipher END,
 identity_mode=CASE WHEN v.identity_mode IS NOT NULL THEN 'anonymous' END,dictionary_version=NULL,nickname_version=NULL,
 public_body=NULL,public_identity=NULL
 FROM jsonb_to_recordset(p_versions) AS x(content_version bigint,body_cipher jsonb,identity_cipher jsonb)
 WHERE v.comment_id=p_id AND v.content_version=x.content_version;
 DELETE FROM public.moderation_scans WHERE task_id IN (SELECT t.id FROM public.moderation_tasks t JOIN public.content_registry r ON r.id=t.content_id WHERE r.kind='wish_comment' AND r.entity_id=p_id);
 UPDATE public.moderation_tasks SET reason=CASE WHEN decision='rejected' THEN '普通副本已清理' ELSE NULL END,revision_suggestion=NULL
 WHERE content_id IN (SELECT id FROM public.content_registry WHERE kind='wish_comment' AND entity_id=p_id);

END $$;
COMMENT ON FUNCTION public.clear_held_wish_comment(p_token bytea, p_id uuid, p_versions jsonb) IS '经有效会话仅清除本人受隐私保护评论的普通密文和审核片段，不解除屏障或改变审核决定';
REVOKE ALL ON FUNCTION public.clear_held_wish_comment(bytea,uuid,jsonb) FROM PUBLIC;
