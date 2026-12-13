CREATE TABLE public.community_guides (
    id uuid PRIMARY KEY,
    owner_id uuid NOT NULL REFERENCES public.accounts(id),
    version bigint NOT NULL CHECK (version > 0),
    title text NOT NULL,
    body text NOT NULL,
    category text NOT NULL CHECK (category IN ('life','competition','innovation','food','travel','other')),
    image_ids jsonb NOT NULL DEFAULT '[]',
    status text NOT NULL CHECK (status IN ('draft','pending','published','rejected','withdrawn','deleted')),
    active_attempt uuid,
    public_attempt uuid,
    first_published_at timestamptz,
    updated_at timestamptz NOT NULL,
    hidden boolean NOT NULL DEFAULT false,
    recommended boolean NOT NULL DEFAULT false,
    recommendation_version bigint NOT NULL DEFAULT 1
);
COMMENT ON TABLE public.community_guides IS '攻略稳定主记录、作者草稿与当前公开指针';
COMMENT ON COLUMN public.community_guides.id IS '攻略标识';
COMMENT ON COLUMN public.community_guides.owner_id IS '作者账号';
COMMENT ON COLUMN public.community_guides.version IS '作者及运营写入代次';
COMMENT ON COLUMN public.community_guides.title IS '当前草稿标题';
COMMENT ON COLUMN public.community_guides.body IS '当前草稿正文';
COMMENT ON COLUMN public.community_guides.category IS '当前草稿分类';
COMMENT ON COLUMN public.community_guides.image_ids IS '草稿配图顺序';
COMMENT ON COLUMN public.community_guides.status IS '作者当前稿件状态';
COMMENT ON COLUMN public.community_guides.active_attempt IS '最近一次审核尝试标识';
COMMENT ON COLUMN public.community_guides.public_attempt IS '当前公开的审核快照标识';
COMMENT ON COLUMN public.community_guides.first_published_at IS '首次公开时刻';
COMMENT ON COLUMN public.community_guides.updated_at IS '最近稿件操作时刻';
COMMENT ON COLUMN public.community_guides.hidden IS '运营是否下架整篇';
COMMENT ON COLUMN public.community_guides.recommended IS '人工推荐标志';
COMMENT ON COLUMN public.community_guides.recommendation_version IS '人工推荐状态写入版本';
ALTER TABLE public.community_guides ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.community_guides FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.community_guides USING (true) WITH CHECK (true);

CREATE TABLE public.community_guide_attempts (
    id uuid PRIMARY KEY,
    guide_id uuid NOT NULL REFERENCES public.community_guides(id) ON DELETE CASCADE,
    revision bigint NOT NULL CHECK (revision > 0),
    version bigint NOT NULL CHECK (version > 0),
    title text NOT NULL,
    body text NOT NULL,
    category text NOT NULL,
    image_ids jsonb NOT NULL,
    status text NOT NULL CHECK (status IN ('pending','approved','rejected','withdrawn','closed')),
    policy_version bigint,
    reason text NOT NULL DEFAULT '',
    submitted_at timestamptz NOT NULL,
    decided_at timestamptz,
    decided_by uuid REFERENCES public.admin_accounts(id)
);
COMMENT ON TABLE public.community_guide_attempts IS '攻略每次独立送审的不可变内容快照和处理结果';
COMMENT ON COLUMN public.community_guide_attempts.id IS '审核任务标识';
COMMENT ON COLUMN public.community_guide_attempts.guide_id IS '攻略稳定标识';
COMMENT ON COLUMN public.community_guide_attempts.revision IS '快照内容代次';
COMMENT ON COLUMN public.community_guide_attempts.version IS '审核任务写入版本';
COMMENT ON COLUMN public.community_guide_attempts.title IS '送审标题';
COMMENT ON COLUMN public.community_guide_attempts.body IS '送审正文';
COMMENT ON COLUMN public.community_guide_attempts.category IS '送审分类';
COMMENT ON COLUMN public.community_guide_attempts.image_ids IS '送审图片顺序';
COMMENT ON COLUMN public.community_guide_attempts.status IS '当前审核状态';
COMMENT ON COLUMN public.community_guide_attempts.policy_version IS '未认证作者受理时适用的策略版本';
COMMENT ON COLUMN public.community_guide_attempts.reason IS '对作者可读的驳回理由';
COMMENT ON COLUMN public.community_guide_attempts.submitted_at IS '送审受理时刻';
COMMENT ON COLUMN public.community_guide_attempts.decided_at IS '审核处理时刻';
COMMENT ON COLUMN public.community_guide_attempts.decided_by IS '处理运营人员';
ALTER TABLE public.community_guide_attempts ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.community_guide_attempts FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.community_guide_attempts USING (true) WITH CHECK (true);

CREATE TABLE public.community_guide_images (
    id uuid PRIMARY KEY,
    owner_id uuid NOT NULL REFERENCES public.accounts(id),
    media text NOT NULL,
    original bytea NOT NULL,
    preview bytea NOT NULL,
    thumbnail bytea NOT NULL,
    status text NOT NULL CHECK (status IN ('scanning','ready','rejected','failed')),
    created_at timestamptz NOT NULL
);
COMMENT ON TABLE public.community_guide_images IS '攻略作者已预约且独立授权的各规格配图';
COMMENT ON COLUMN public.community_guide_images.id IS '配图标识';
COMMENT ON COLUMN public.community_guide_images.owner_id IS '配图所有者';
COMMENT ON COLUMN public.community_guide_images.media IS '规范化图片媒体类型';
COMMENT ON COLUMN public.community_guide_images.original IS '本人上传的规范化原图';
COMMENT ON COLUMN public.community_guide_images.preview IS '详情预览规格';
COMMENT ON COLUMN public.community_guide_images.thumbnail IS '列表封面规格';
COMMENT ON COLUMN public.community_guide_images.status IS '安全审核结果';
COMMENT ON COLUMN public.community_guide_images.created_at IS '上传受理时刻';
ALTER TABLE public.community_guide_images ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.community_guide_images FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.community_guide_images USING (true) WITH CHECK (true);

CREATE TABLE public.community_guide_likes (
    guide_id uuid NOT NULL REFERENCES public.community_guides(id) ON DELETE CASCADE,
    account_id uuid NOT NULL REFERENCES public.accounts(id),
    created_at timestamptz NOT NULL,
    PRIMARY KEY (guide_id,account_id)
);
COMMENT ON TABLE public.community_guide_likes IS '攻略当前有效点赞关系';
COMMENT ON COLUMN public.community_guide_likes.guide_id IS '所赞攻略';
COMMENT ON COLUMN public.community_guide_likes.account_id IS '点赞账号';
COMMENT ON COLUMN public.community_guide_likes.created_at IS '本次点赞激活时刻';
ALTER TABLE public.community_guide_likes ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.community_guide_likes FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.community_guide_likes USING (true) WITH CHECK (true);

CREATE TABLE public.community_guide_comments (
    id uuid PRIMARY KEY,
    guide_id uuid NOT NULL REFERENCES public.community_guides(id) ON DELETE CASCADE,
    author_id uuid NOT NULL REFERENCES public.accounts(id),
    root_id uuid,
    reply_to_comment_id uuid,
    body text NOT NULL,
    status text NOT NULL CHECK (status IN ('pending','approved','rejected','withdrawn','closed')),
    hidden boolean NOT NULL DEFAULT false,
    version bigint NOT NULL CHECK (version > 0),
    submitted_at timestamptz NOT NULL,
    published_at timestamptz,
    decided_by uuid REFERENCES public.admin_accounts(id),
    reason text NOT NULL DEFAULT '',
    policy_version bigint
);
COMMENT ON TABLE public.community_guide_comments IS '攻略稳定评论与跨版本审核状态';
COMMENT ON COLUMN public.community_guide_comments.id IS '评论或回复标识';
COMMENT ON COLUMN public.community_guide_comments.guide_id IS '所评攻略的稳定标识';
COMMENT ON COLUMN public.community_guide_comments.author_id IS '发言账号';
COMMENT ON COLUMN public.community_guide_comments.root_id IS '归属根楼标识';
COMMENT ON COLUMN public.community_guide_comments.reply_to_comment_id IS '回复指向的原评论标识';
COMMENT ON COLUMN public.community_guide_comments.body IS '发言正文';
COMMENT ON COLUMN public.community_guide_comments.status IS '当前评论审核与撤回状态';
COMMENT ON COLUMN public.community_guide_comments.hidden IS '运营是否隐藏';
COMMENT ON COLUMN public.community_guide_comments.version IS '评论写入版本';
COMMENT ON COLUMN public.community_guide_comments.submitted_at IS '首次受理时刻';
COMMENT ON COLUMN public.community_guide_comments.published_at IS '首次审核公开时刻';
COMMENT ON COLUMN public.community_guide_comments.decided_by IS '审核人员';
COMMENT ON COLUMN public.community_guide_comments.reason IS '审核驳回原因';
COMMENT ON COLUMN public.community_guide_comments.policy_version IS '未认证发言受理时的策略版本';
ALTER TABLE public.community_guide_comments ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.community_guide_comments FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.community_guide_comments USING (true) WITH CHECK (true);

CREATE TABLE public.community_guide_recommendation_settings (
    id smallint PRIMARY KEY CHECK (id=1),
    display_count integer NOT NULL CHECK (display_count BETWEEN 1 AND 20),
    version bigint NOT NULL CHECK (version > 0)
);
COMMENT ON TABLE public.community_guide_recommendation_settings IS '首页攻略展示数量和乐观版本';
COMMENT ON COLUMN public.community_guide_recommendation_settings.id IS '全局配置单例';
COMMENT ON COLUMN public.community_guide_recommendation_settings.display_count IS '首页攻略展示数量';
COMMENT ON COLUMN public.community_guide_recommendation_settings.version IS '配置写入版本';
ALTER TABLE public.community_guide_recommendation_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.community_guide_recommendation_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.community_guide_recommendation_settings USING (true) WITH CHECK (true);

CREATE TABLE public.community_guide_actions (
    id uuid PRIMARY KEY,
    operator_id uuid NOT NULL REFERENCES public.admin_accounts(id),
    target_id uuid NOT NULL,
    operation text NOT NULL,
    before jsonb NOT NULL,
    after jsonb NOT NULL,
    reason text NOT NULL DEFAULT '',
    changed_at timestamptz NOT NULL
);
COMMENT ON TABLE public.community_guide_actions IS '攻略、评论与推荐运营审计';
COMMENT ON COLUMN public.community_guide_actions.id IS '审计记录标识';
COMMENT ON COLUMN public.community_guide_actions.operator_id IS '运营操作者';
COMMENT ON COLUMN public.community_guide_actions.target_id IS '目标攻略、评论或配置标识';
COMMENT ON COLUMN public.community_guide_actions.operation IS '操作种类';
COMMENT ON COLUMN public.community_guide_actions.before IS '修改前状态投影';
COMMENT ON COLUMN public.community_guide_actions.after IS '修改后状态投影';
COMMENT ON COLUMN public.community_guide_actions.reason IS '治理或驳回理由';
COMMENT ON COLUMN public.community_guide_actions.changed_at IS '运营操作提交时间';
ALTER TABLE public.community_guide_actions ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.community_guide_actions FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.community_guide_actions USING (true) WITH CHECK (true);

CREATE INDEX community_guides_author_idx ON public.community_guides (owner_id,updated_at DESC,id DESC);
CREATE INDEX community_guides_public_idx ON public.community_guides (first_published_at DESC,id) WHERE public_attempt IS NOT NULL AND NOT hidden AND status <> 'deleted';
CREATE UNIQUE INDEX community_guide_attempts_pending_idx ON public.community_guide_attempts (guide_id) WHERE status='pending';
CREATE INDEX community_guide_attempts_status_idx ON public.community_guide_attempts (status,submitted_at DESC,id);
CREATE INDEX community_guide_comments_roots_idx ON public.community_guide_comments (guide_id,root_id,published_at,id);
CREATE INDEX community_guide_comments_review_idx ON public.community_guide_comments (status,submitted_at DESC,id);
INSERT INTO public.community_guide_recommendation_settings VALUES (1,3,1);
ALTER TABLE public.content_publishing_policy ADD COLUMN guide_requires_verification boolean NOT NULL DEFAULT false;
COMMENT ON COLUMN public.content_publishing_policy.guide_requires_verification IS '攻略送审与重提是否要求学生认证';
ALTER TABLE public.content_favorites DROP CONSTRAINT content_favorites_target_kind_check, ADD CONSTRAINT content_favorites_target_kind_check CHECK(target_kind IN ('wish','whisper_post','resource','guide'));
