CREATE TABLE public.collection_events (
    id uuid PRIMARY KEY,
    title text NOT NULL CHECK (btrim(title) <> ''),
    intro text NOT NULL CHECK (btrim(intro) <> ''),
    mode text NOT NULL CHECK (mode IN ('internal', 'external', 'info')),
    opens_at timestamptz NOT NULL,
    closes_at timestamptz NOT NULL CHECK (closes_at > opens_at),
    external_url text NOT NULL DEFAULT '',
    published boolean NOT NULL,
    version bigint NOT NULL CHECK (version > 0),
    CHECK ((mode = 'external') = (external_url <> ''))
);
COMMENT ON TABLE public.collection_events IS '小程序活动征集及当前渠道配置';
COMMENT ON COLUMN public.collection_events.id IS '活动稳定标识';
COMMENT ON COLUMN public.collection_events.title IS '活动标题';
COMMENT ON COLUMN public.collection_events.intro IS '活动纯文字说明';
COMMENT ON COLUMN public.collection_events.mode IS '站内稿件、外部页面或仅说明';
COMMENT ON COLUMN public.collection_events.opens_at IS '含边界的服务端开启时刻';
COMMENT ON COLUMN public.collection_events.closes_at IS '不含边界的服务端关闭时刻';
COMMENT ON COLUMN public.collection_events.external_url IS '当前外部渠道网址';
COMMENT ON COLUMN public.collection_events.published IS '活动是否允许公开直达';
COMMENT ON COLUMN public.collection_events.version IS '活动配置乐观版本';

CREATE TABLE public.community_home_banners (
    id uuid PRIMARY KEY,
    title text NOT NULL CHECK (btrim(title) <> ''),
    image_asset_id text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('event', 'article', 'profile')),
    target_value text NOT NULL CHECK (btrim(target_value) <> ''),
    position integer NOT NULL CHECK (position >= 0),
    online boolean NOT NULL,
    version bigint NOT NULL CHECK (version > 0)
);
CREATE INDEX community_home_banners_public_idx ON public.community_home_banners (position,id) WHERE online;
COMMENT ON TABLE public.community_home_banners IS '首页可运营轮播与独立目标设置';
COMMENT ON COLUMN public.community_home_banners.id IS '轮播项稳定标识';
COMMENT ON COLUMN public.community_home_banners.title IS '首页轮播标题';
COMMENT ON COLUMN public.community_home_banners.image_asset_id IS '已核准的固定素材编号';
COMMENT ON COLUMN public.community_home_banners.kind IS '活动、公众号文章或公众号主页';
COMMENT ON COLUMN public.community_home_banners.target_value IS '当前目标对应的单一值';
COMMENT ON COLUMN public.community_home_banners.position IS '在运营图序列中的排序值';
COMMENT ON COLUMN public.community_home_banners.online IS '运营项是否允许展示';
COMMENT ON COLUMN public.community_home_banners.version IS '轮播配置乐观版本';

CREATE TABLE public.collection_submissions (
    id uuid PRIMARY KEY,
    event_id uuid NOT NULL REFERENCES public.collection_events(id),
    account_id uuid NOT NULL REFERENCES public.accounts(id),
    receipt_no text UNIQUE NOT NULL,
    accepted_at timestamptz NOT NULL,
    event_title_at_accept text NOT NULL,
    title text NOT NULL CHECK (btrim(title) <> ''),
    body text NOT NULL CHECK (btrim(body) <> ''),
    status text NOT NULL CHECK (status IN ('pending', 'processing', 'accepted', 'rejected')),
    version bigint NOT NULL CHECK (version > 0)
);
CREATE INDEX collection_submissions_account_idx ON public.collection_submissions (account_id,accepted_at DESC,id DESC);
CREATE INDEX collection_submissions_event_idx ON public.collection_submissions (event_id,accepted_at DESC,id DESC);
CREATE INDEX collection_submissions_status_idx ON public.collection_submissions (event_id,status,accepted_at DESC,id DESC);
COMMENT ON TABLE public.collection_submissions IS '站内活动投稿及不可变的受理回执';
COMMENT ON COLUMN public.collection_submissions.id IS '稿件稳定标识';
COMMENT ON COLUMN public.collection_submissions.event_id IS '所属征集活动';
COMMENT ON COLUMN public.collection_submissions.account_id IS '投稿人内部账号';
COMMENT ON COLUMN public.collection_submissions.receipt_no IS '全局唯一且不可变的受理编号';
COMMENT ON COLUMN public.collection_submissions.accepted_at IS '首次受理时刻';
COMMENT ON COLUMN public.collection_submissions.event_title_at_accept IS '首次受理时的活动标题';
COMMENT ON COLUMN public.collection_submissions.title IS '本人及有权运营可读的稿件标题';
COMMENT ON COLUMN public.collection_submissions.body IS '本人及有权运营可读的稿件正文';
COMMENT ON COLUMN public.collection_submissions.status IS '当前运营处理状态';
COMMENT ON COLUMN public.collection_submissions.version IS '运营处理乐观版本';

CREATE TABLE public.collection_submission_actions (
    id uuid PRIMARY KEY,
    submission_id uuid NOT NULL REFERENCES public.collection_submissions(id) ON DELETE CASCADE,
    admin_id uuid NOT NULL REFERENCES public.admin_accounts(id),
    from_status text NOT NULL,
    to_status text NOT NULL,
    changed_at timestamptz NOT NULL,
    version bigint NOT NULL CHECK (version > 1),
    UNIQUE(submission_id,version)
);
COMMENT ON TABLE public.collection_submission_actions IS '活动稿件处理状态变更记录';
COMMENT ON COLUMN public.collection_submission_actions.id IS '处理动作标识';
COMMENT ON COLUMN public.collection_submission_actions.submission_id IS '被处理稿件标识';
COMMENT ON COLUMN public.collection_submission_actions.admin_id IS '处理运营人员';
COMMENT ON COLUMN public.collection_submission_actions.from_status IS '变更前的状态';
COMMENT ON COLUMN public.collection_submission_actions.to_status IS '变更后的状态';
COMMENT ON COLUMN public.collection_submission_actions.changed_at IS '状态变更提交时刻';
COMMENT ON COLUMN public.collection_submission_actions.version IS '状态变更后的稿件版本';

CREATE TABLE public.collection_configuration_actions (
    id uuid PRIMARY KEY,
    admin_id uuid NOT NULL REFERENCES public.admin_accounts(id),
    target_kind text NOT NULL CHECK (target_kind IN ('event','banner')),
    target_id uuid NOT NULL,
    before jsonb NOT NULL,
    after jsonb NOT NULL,
    changed_at timestamptz NOT NULL
);
COMMENT ON TABLE public.collection_configuration_actions IS '征集活动与轮播配置的历史修改审计';
COMMENT ON COLUMN public.collection_configuration_actions.id IS '配置操作标识';
COMMENT ON COLUMN public.collection_configuration_actions.admin_id IS '配置操作者';
COMMENT ON COLUMN public.collection_configuration_actions.target_kind IS '配置对象类型';
COMMENT ON COLUMN public.collection_configuration_actions.target_id IS '配置对象稳定标识';
COMMENT ON COLUMN public.collection_configuration_actions.before IS '修改前的配置快照，首次建立为空';
COMMENT ON COLUMN public.collection_configuration_actions.after IS '已提交的配置快照';
COMMENT ON COLUMN public.collection_configuration_actions.changed_at IS '配置提交时刻';

ALTER TABLE public.collection_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.collection_events FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.collection_events USING (true) WITH CHECK (true);

ALTER TABLE public.community_home_banners ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.community_home_banners FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.community_home_banners USING (true) WITH CHECK (true);

ALTER TABLE public.collection_submissions ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.collection_submissions FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.collection_submissions USING (true) WITH CHECK (true);

ALTER TABLE public.collection_submission_actions ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.collection_submission_actions FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.collection_submission_actions USING (true) WITH CHECK (true);

ALTER TABLE public.collection_configuration_actions ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.collection_configuration_actions FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.collection_configuration_actions USING (true) WITH CHECK (true);
