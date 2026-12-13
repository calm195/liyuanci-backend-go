DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM public.admin_account_actions WHERE action_kind = 'community_permissions_change') THEN
    RAISE EXCEPTION '已存在社区权限变更记录，须保留兼容结构供审计使用';
  END IF;
END;
$$;

ALTER TABLE public.admin_account_actions
  DROP COLUMN after_permissions,
  DROP COLUMN before_permissions,
  DROP CONSTRAINT admin_account_actions_action_kind_check,
  ADD CONSTRAINT admin_account_actions_action_kind_check CHECK (
    action_kind IN ('bootstrap', 'create', 'password_change', 'roles_change')
  );
ALTER TABLE public.admin_accounts DROP COLUMN community_permissions;

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM public.content_visibility_actions) THEN
    RAISE EXCEPTION '已存在运营可见性操作，须保留屏障及审计';
  END IF;
END;
$$;
DROP TABLE public.content_visibility_actions;
ALTER TABLE public.wishes DROP COLUMN visibility_revision, DROP COLUMN operational_hidden;
ALTER TABLE public.whisper_posts DROP COLUMN visibility_revision, DROP COLUMN operational_hidden;
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM public.accounts WHERE anonymous_code IS NOT NULL) THEN
    RAISE EXCEPTION '已分配匿名码，须保留映射及独立占用';
  END IF;
END;
$$;
ALTER TABLE public.accounts DROP COLUMN anonymous_code;
