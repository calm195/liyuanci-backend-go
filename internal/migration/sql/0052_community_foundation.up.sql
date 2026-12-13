ALTER TABLE public.admin_accounts
  ADD COLUMN community_permissions jsonb NOT NULL DEFAULT '[]' CHECK (
    jsonb_typeof(community_permissions) = 'array' AND
    community_permissions <@ '["guide_recommendations", "banner_configuration", "activity_configuration"]'::jsonb
  );
COMMENT ON COLUMN public.admin_accounts.community_permissions IS '独立授予的攻略推荐、轮播配置与活动配置权限';

ALTER TABLE public.admin_account_actions
  DROP CONSTRAINT admin_account_actions_action_kind_check,
  ADD CONSTRAINT admin_account_actions_action_kind_check CHECK (
    action_kind IN ('bootstrap', 'create', 'password_change', 'roles_change', 'community_permissions_change')
  ),
  ADD COLUMN before_permissions jsonb,
  ADD COLUMN after_permissions jsonb;
COMMENT ON COLUMN public.admin_account_actions.before_permissions IS '社区运营权限变更前的授权集合';
COMMENT ON COLUMN public.admin_account_actions.after_permissions IS '社区运营权限变更后的授权集合';

ALTER TABLE public.wishes
  ADD COLUMN operational_hidden boolean NOT NULL DEFAULT false,
  ADD COLUMN visibility_revision bigint NOT NULL DEFAULT 0 CHECK (visibility_revision >= 0);
COMMENT ON COLUMN public.wishes.operational_hidden IS '运营是否隐藏公共心愿正文，不影响已有应愿及还愿故事';
COMMENT ON COLUMN public.wishes.visibility_revision IS '运营可见性版本，独立于业务及审核版本';
ALTER TABLE public.whisper_posts
  ADD COLUMN operational_hidden boolean NOT NULL DEFAULT false,
  ADD COLUMN visibility_revision bigint NOT NULL DEFAULT 0 CHECK (visibility_revision >= 0);
COMMENT ON COLUMN public.whisper_posts.operational_hidden IS '运营是否隐藏公共悄悄话正文';
COMMENT ON COLUMN public.whisper_posts.visibility_revision IS '运营可见性版本，独立于业务及审核版本';

CREATE TABLE public.content_visibility_actions (
 id uuid PRIMARY KEY,
 target_kind text NOT NULL CHECK (target_kind IN ('wish','whisper_post')),
 target_id uuid NOT NULL,
 actor_id uuid NOT NULL REFERENCES public.admin_accounts(id),
 previous_hidden boolean NOT NULL,
 hidden boolean NOT NULL,
 revision bigint NOT NULL CHECK (revision >= 1),
 reason text NOT NULL CHECK (length(btrim(reason)) BETWEEN 1 AND 500),
 request_id text NOT NULL,
 at timestamptz NOT NULL,
 UNIQUE (target_kind, target_id, revision)
);
COMMENT ON TABLE public.content_visibility_actions IS '运营隐藏或恢复内容的事务审计和回执';
COMMENT ON COLUMN public.content_visibility_actions.id IS '操作标识';
COMMENT ON COLUMN public.content_visibility_actions.target_kind IS '心愿或悄悄话';
COMMENT ON COLUMN public.content_visibility_actions.target_id IS '内容标识';
COMMENT ON COLUMN public.content_visibility_actions.actor_id IS '执行操作的后台账号';
COMMENT ON COLUMN public.content_visibility_actions.previous_hidden IS '操作前隐藏状态';
COMMENT ON COLUMN public.content_visibility_actions.hidden IS '操作后隐藏状态';
COMMENT ON COLUMN public.content_visibility_actions.revision IS '操作后采用的可见性版本';
COMMENT ON COLUMN public.content_visibility_actions.reason IS '操作理由';
COMMENT ON COLUMN public.content_visibility_actions.request_id IS '请求技术标识';
COMMENT ON COLUMN public.content_visibility_actions.at IS '操作记录时间';

ALTER TABLE public.content_visibility_actions ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.content_visibility_actions FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.content_visibility_actions USING (true) WITH CHECK (true);

ALTER TABLE public.accounts ADD COLUMN anonymous_code text COLLATE "C" UNIQUE CHECK (
 anonymous_code ~ '^[A-Za-z0-9]{6}$' AND anonymous_code ~ '[A-Za-z]' AND anonymous_code ~ '[0-9]'
);
COMMENT ON COLUMN public.accounts.anonymous_code IS '当前账号固定匿名码；永久占用只在独立目录保存，注销清除账号关联';
