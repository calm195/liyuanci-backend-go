-- 课程短评独立归属到课程，不依赖任课老师。
CREATE TABLE public.learning_course_comments (
    id uuid PRIMARY KEY,
    course_id uuid NOT NULL REFERENCES public.learning_courses(id),
    author_id uuid NOT NULL REFERENCES public.accounts(id),
    previous_comment_id uuid REFERENCES public.learning_course_comments(id) ON DELETE SET NULL,
    body_cipher jsonb NOT NULL,
    status text NOT NULL CHECK (status IN ('pending','published','rejected','withdrawn','removed')),
    reason text NOT NULL DEFAULT '',
    version bigint NOT NULL DEFAULT 1 CHECK (version>0),
    created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    published_at timestamptz,
    CHECK (status NOT IN ('published','removed') OR published_at IS NOT NULL)
);
COMMENT ON TABLE public.learning_course_comments IS '按课程隔离的匿名短评与本人回执';
COMMENT ON COLUMN public.learning_course_comments.id IS '评论随机技术标识';
COMMENT ON COLUMN public.learning_course_comments.course_id IS '不可更换的课程';
COMMENT ON COLUMN public.learning_course_comments.author_id IS '私有作者引用，离开账户后清理';
COMMENT ON COLUMN public.learning_course_comments.previous_comment_id IS '从未通过回执新建时关联的原尝试';
COMMENT ON COLUMN public.learning_course_comments.body_cipher IS '绑定评论和正文版本的密文';
COMMENT ON COLUMN public.learning_course_comments.status IS '评论业务状态，待审记录同时是人工复核队列来源';
COMMENT ON COLUMN public.learning_course_comments.reason IS '可向本人说明的驳回或下架原因';
COMMENT ON COLUMN public.learning_course_comments.version IS '业务变更版本，正文创建后固定';
COMMENT ON COLUMN public.learning_course_comments.created_at IS '评论提交时间';
COMMENT ON COLUMN public.learning_course_comments.published_at IS '评论首次公开时间';

ALTER TABLE public.learning_course_comments ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.learning_course_comments FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.learning_course_comments USING (true) WITH CHECK (true);
REVOKE ALL ON public.learning_course_comments FROM PUBLIC;

CREATE UNIQUE INDEX learning_course_comment_one_active ON public.learning_course_comments(course_id,author_id) WHERE status IN ('pending','published');
CREATE INDEX learning_course_comment_feed ON public.learning_course_comments(course_id,published_at DESC,id DESC) WHERE status='published';
CREATE INDEX learning_course_comment_author ON public.learning_course_comments(author_id,created_at DESC,id DESC);
CREATE INDEX learning_course_comment_review ON public.learning_course_comments(created_at DESC,id DESC) WHERE status='pending';

ALTER TABLE public.content_registry DROP CONSTRAINT content_registry_kind_check;
ALTER TABLE public.content_registry ADD CONSTRAINT content_registry_kind_check CHECK(kind IN ('wish','wish_comment','application','message','story','whisper_post','whisper_comment','whisper_nickname','whisper_capsule','learning_offering_comment','learning_course_comment'));
ALTER TABLE public.reports DROP CONSTRAINT reports_target_kind_check;
ALTER TABLE public.reports ADD CONSTRAINT reports_target_kind_check CHECK(target_kind IN ('wish','wish_comment','application','message','story','account','whisper_post','whisper_comment','learning_offering_comment','learning_course_comment'));
CREATE UNIQUE INDEX learning_course_comment_report_once ON public.reports(reporter_id,target_id) WHERE target_kind='learning_course_comment';
CREATE INDEX learning_course_comment_report_queue ON public.reports(created_at DESC,id DESC) WHERE target_kind='learning_course_comment';
CREATE INDEX learning_course_comment_report_target ON public.reports(target_id) WHERE target_kind='learning_course_comment';

ALTER TABLE public.report_types DROP CONSTRAINT report_types_scope_check;
ALTER TABLE public.report_types ADD CONSTRAINT report_types_scope_check CHECK (scope IN ('general','learning_offering_comment','learning_course_comment'));
CREATE INDEX collection_submission_groups ON public.collection_submissions(account_id,event_id,accepted_at DESC,id DESC);
CREATE INDEX learning_experience_history ON public.learning_offering_comments(author_id,created_at DESC,id DESC);
