-- 运营预览与互动关联表隔离。函数仅返回已知内容的计数或匿名映射是否完整。
CREATE FUNCTION public.admin_wish_support_count(target uuid) RETURNS bigint
LANGUAGE sql STABLE STRICT SECURITY DEFINER SET search_path=pg_catalog AS $$
    SELECT count(*) FROM public.wish_supports s
    JOIN public.accounts a ON a.id=s.account_id AND a.lifecycle='active'
    WHERE s.wish_id=target
$$;
CREATE FUNCTION public.admin_whisper_hug_count(target uuid, observed timestamptz) RETURNS bigint
LANGUAGE sql STABLE STRICT SECURITY DEFINER SET search_path=pg_catalog AS $$
    SELECT count(*) FROM public.whisper_hugs h
    JOIN public.accounts a ON a.id=h.actor_id AND a.lifecycle='active'
    WHERE h.post_id=target AND h.active AND NOT EXISTS(
        SELECT 1 FROM public.penalties p WHERE p.account_id=a.id AND p.revoked_at IS NULL
        AND p.action_kind IN ('mute','ban') AND p.starts_at<=observed AND (p.ends_at IS NULL OR p.ends_at>observed))
$$;
CREATE FUNCTION public.admin_whisper_has_alias(kind text, target uuid) RETURNS boolean
LANGUAGE sql STABLE STRICT SECURITY DEFINER SET search_path=pg_catalog AS $$
    SELECT CASE kind
    WHEN 'post' THEN EXISTS(SELECT 1 FROM public.whisper_posts p JOIN public.whisper_aliases a
        ON a.post_id=p.id AND a.actor_id=p.owner_id WHERE p.id=target)
    WHEN 'comment' THEN EXISTS(SELECT 1 FROM public.whisper_comments c JOIN public.whisper_aliases a
        ON a.post_id=c.post_id AND a.actor_id=c.author_id WHERE c.id=target)
    ELSE false END
$$;
REVOKE ALL ON FUNCTION public.admin_wish_support_count(uuid),public.admin_whisper_hug_count(uuid,timestamptz),public.admin_whisper_has_alias(text,uuid) FROM PUBLIC;
COMMENT ON FUNCTION public.admin_wish_support_count(uuid) IS '运营预览读取当前可见支持总数，不提供支持人关联';
COMMENT ON FUNCTION public.admin_whisper_hug_count(uuid,timestamptz) IS '运营预览按同一快照读取有效抱抱数，不提供参与人关联';
COMMENT ON FUNCTION public.admin_whisper_has_alias(text,uuid) IS '用内容编号检查帖或评论的匿名映射存在性，不接受账号编号';
