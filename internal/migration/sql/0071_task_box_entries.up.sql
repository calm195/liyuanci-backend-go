ALTER TABLE public.admin_accounts DROP CONSTRAINT admin_accounts_community_permissions_check,
 ADD CONSTRAINT admin_accounts_community_permissions_check CHECK (jsonb_typeof(community_permissions)='array' AND
 community_permissions <@ '["guide_recommendations","banner_configuration","activity_configuration","task_box_configuration","task_box_history"]'::jsonb);

CREATE TABLE public.task_box_entries (
    id uuid PRIMARY KEY,
    wish_id uuid NOT NULL REFERENCES public.wishes(id),
    author_id uuid NOT NULL REFERENCES public.accounts(id),
    nickname_version bigint,
    parent_id uuid,
    parent_version bigint NOT NULL,
    type text NOT NULL CHECK(type IN ('task','feedback','reply','report','image','seal')),
    kind text NOT NULL,
    status text NOT NULL CHECK(status IN ('pending','approved','withdrawn','removed','rejected','not_accepted')),
    version bigint NOT NULL CHECK(version>0),
    revision bigint NOT NULL CHECK(revision>0),
    payload jsonb,
    receipt text,
    created_at timestamptz NOT NULL,
    visible_from timestamptz,
    notified_at timestamptz,
    UNIQUE(id,wish_id),
    FOREIGN KEY(parent_id,wish_id) REFERENCES public.task_box_entries(id,wish_id) ON DELETE CASCADE,
    CHECK ((type IN ('task','seal')) = (parent_id IS NULL)),
    CHECK ((type IN ('task','seal')) = (receipt IS NOT NULL))
);
COMMENT ON TABLE public.task_box_entries IS '任务盒封存投递、反馈、讨论及治理记录';
COMMENT ON COLUMN public.task_box_entries.id IS '内容标识';
COMMENT ON COLUMN public.task_box_entries.wish_id IS '所属心愿';
COMMENT ON COLUMN public.task_box_entries.nickname_version IS '审核昵称引用版本，撤销后联动隐藏';
COMMENT ON COLUMN public.task_box_entries.author_id IS '作者';
COMMENT ON COLUMN public.task_box_entries.parent_id IS '绑定任务或举报目标';
COMMENT ON COLUMN public.task_box_entries.parent_version IS '目标正文版本';
COMMENT ON COLUMN public.task_box_entries.type IS '内容类型';
COMMENT ON COLUMN public.task_box_entries.kind IS '任务类别或图片类型';
COMMENT ON COLUMN public.task_box_entries.status IS '审核状态';
COMMENT ON COLUMN public.task_box_entries.version IS '操作版本';
COMMENT ON COLUMN public.task_box_entries.revision IS '正文版本';
COMMENT ON COLUMN public.task_box_entries.payload IS '正文与图片密文';
COMMENT ON COLUMN public.task_box_entries.receipt IS '投递或封键摘要';
COMMENT ON COLUMN public.task_box_entries.created_at IS '受理时刻';
COMMENT ON COLUMN public.task_box_entries.visible_from IS '最早公开时刻';
COMMENT ON COLUMN public.task_box_entries.notified_at IS '开盒提醒登记时刻';

CREATE TABLE public.task_box_logs (
    id uuid PRIMARY KEY,
    event_id uuid NOT NULL REFERENCES public.task_box_events(id),
    entry_id uuid REFERENCES public.task_box_entries(id) ON DELETE CASCADE,
    admin_id uuid NOT NULL REFERENCES public.admin_accounts(id),
    action text NOT NULL,
    version bigint NOT NULL,
    snapshot jsonb NOT NULL,
    created_at timestamptz NOT NULL
);
COMMENT ON TABLE public.task_box_logs IS '任务盒配置和审核审计';
COMMENT ON COLUMN public.task_box_logs.id IS '操作标识';
COMMENT ON COLUMN public.task_box_logs.event_id IS '活动标识';
COMMENT ON COLUMN public.task_box_logs.entry_id IS '审核对象';
COMMENT ON COLUMN public.task_box_logs.admin_id IS '操作员';
COMMENT ON COLUMN public.task_box_logs.action IS '操作类型';
COMMENT ON COLUMN public.task_box_logs.version IS '结果版本';
COMMENT ON COLUMN public.task_box_logs.snapshot IS '活动配置快照或加密的审核理由';
COMMENT ON COLUMN public.task_box_logs.created_at IS '操作时间';

CREATE UNIQUE INDEX task_box_receipt ON public.task_box_entries(author_id,wish_id,receipt) WHERE receipt IS NOT NULL;
CREATE UNIQUE INDEX task_box_feedback_once ON public.task_box_entries(parent_id,parent_version)
 WHERE type='feedback' AND status IN ('pending','approved');
CREATE INDEX task_box_reveal ON public.task_box_entries(wish_id,visible_from,id) WHERE status='approved';
CREATE INDEX task_box_parent ON public.task_box_entries(parent_id,parent_version);
CREATE INDEX task_box_review ON public.task_box_entries(type,status,created_at,id);
CREATE INDEX task_box_sender ON public.task_box_entries(author_id,created_at,id);
CREATE INDEX task_box_log_event ON public.task_box_logs(event_id,created_at);

ALTER TABLE public.student_media_reservations DROP CONSTRAINT student_media_reservations_purpose_check,
 ADD CONSTRAINT student_media_reservations_purpose_check CHECK(purpose IN ('avatar','wish','whisper','task_box_feedback'));

ALTER TABLE public.task_box_entries ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.task_box_entries FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.task_box_entries USING (true) WITH CHECK (true);
REVOKE ALL ON public.task_box_entries FROM PUBLIC;

ALTER TABLE public.task_box_logs ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.task_box_logs FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.task_box_logs USING (true) WITH CHECK (true);
REVOKE ALL ON public.task_box_logs FROM PUBLIC;
