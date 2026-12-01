CREATE TABLE public.learning_applications (
    id uuid PRIMARY KEY,
    applicant_id uuid NOT NULL REFERENCES public.accounts(id),
    kind text NOT NULL CHECK (kind IN ('teacher','course','offering')),
    status text NOT NULL CHECK (status IN ('pending','approved','rejected')),
    version bigint NOT NULL CHECK (version BETWEEN 1 AND 9007199254740991),
    facts jsonb NOT NULL CHECK (jsonb_typeof(facts)='object'),
    college_id uuid REFERENCES public.learning_colleges(id),
    teacher_id uuid REFERENCES public.learning_teachers(id),
    course_id uuid REFERENCES public.learning_courses(id),
    source_cipher jsonb,
    resubmits_id uuid REFERENCES public.learning_applications(id) ON DELETE SET NULL,
    vote_choice text CHECK (vote_choice IN ('strict','balanced','relaxed')),
    vote_state text NOT NULL CHECK (vote_state IN ('none','applied','deferred','superseded','discarded')),
    vote_seq bigint NOT NULL CHECK (vote_seq>=0),
    submitted_at timestamptz NOT NULL,
    submit_key bytea NOT NULL,
    submit_hash bytea NOT NULL,
    decided_at timestamptz,
    reviewer_id uuid REFERENCES public.admin_accounts(id),
    decision_key bytea,
    decision_hash bytea,
    reason_cipher jsonb,
    outcome text CHECK (outcome IN ('created','filled','existing')),
    target_id uuid,
    filled_fields jsonb,
    text_review_state text NOT NULL DEFAULT 'none' CHECK (text_review_state IN ('none','required','approved')),
    text_reviewer_id uuid REFERENCES public.admin_accounts(id),
    text_reviewed_at timestamptz,
    text_review_key bytea,
    text_review_hash bytea,

    CHECK ((text_review_state='approved' AND num_nonnulls(text_reviewer_id,text_reviewed_at,text_review_key,text_review_hash)=4)
        OR (text_review_state<>'approved' AND num_nonnulls(text_reviewer_id,text_reviewed_at,text_review_key,text_review_hash)=0)),
    CHECK (kind<>'offering' OR text_review_state='none'),
    CHECK (NOT (facts ? 'name') AND NOT (facts ? 'note') AND (kind='offering' OR source_cipher IS NOT NULL)),
    CHECK (CASE kind
        WHEN 'teacher' THEN facts ? 'college_id' AND facts->>'college_id'=college_id::text
        WHEN 'course' THEN facts ? 'type' AND facts->>'type' IN ('general_elective','professional_required','professional_elective')
        WHEN 'offering' THEN facts ?& ARRAY['teacher_id','course_id']
            AND facts->>'teacher_id'=teacher_id::text AND facts->>'course_id'=course_id::text
        ELSE false END),
    CHECK ((NOT (facts ? 'classroom_weeks') OR (jsonb_typeof(facts->'classroom_weeks')='number' AND (facts->>'classroom_weeks')::integer>=0))
        AND (NOT (facts ? 'lab_weeks') OR (jsonb_typeof(facts->'lab_weeks')='number' AND (facts->>'lab_weeks')::integer>=0))),
    CHECK (NOT (facts ? 'grading') OR (
        jsonb_typeof(facts->'grading')='object' AND (facts->'grading') ?& ARRAY['regular','exam','paper','lab']
        AND (facts->'grading'->>'regular')::integer BETWEEN 0 AND 100
        AND (facts->'grading'->>'exam')::integer BETWEEN 0 AND 100
        AND (facts->'grading'->>'paper')::integer BETWEEN 0 AND 100
        AND (facts->'grading'->>'lab')::integer BETWEEN 0 AND 100
        AND (facts->'grading'->>'regular')::integer+(facts->'grading'->>'exam')::integer+
            (facts->'grading'->>'paper')::integer+(facts->'grading'->>'lab')::integer=100)),
    UNIQUE (applicant_id, submit_key),
    CHECK ((kind='teacher' AND college_id IS NOT NULL AND course_id IS NULL AND teacher_id IS NULL) OR (kind='course' AND num_nonnulls(college_id,course_id,teacher_id)=0) OR (kind='offering' AND college_id IS NULL AND course_id IS NOT NULL AND teacher_id IS NOT NULL)),
    CHECK ((vote_state='none' AND vote_choice IS NULL AND vote_seq=0) OR (kind='offering' AND vote_state<>'none' AND vote_choice IS NOT NULL AND vote_seq>0)),
    CHECK ((status='pending' AND num_nonnulls(decided_at,reviewer_id,decision_key,decision_hash,reason_cipher,outcome,target_id)=0) OR (status='approved' AND num_nonnulls(decided_at,reviewer_id,decision_key,decision_hash,outcome,target_id)=6 AND reason_cipher IS NULL) OR (status='rejected' AND num_nonnulls(decided_at,reviewer_id,decision_key,decision_hash,reason_cipher)=5 AND target_id IS NULL AND outcome IS NULL))
);
COMMENT ON TABLE public.learning_applications IS '学习目录学生申请';
COMMENT ON COLUMN public.learning_applications.id IS '申请标识';
COMMENT ON COLUMN public.learning_applications.applicant_id IS '申请账号';
COMMENT ON COLUMN public.learning_applications.kind IS '申请类型';
COMMENT ON COLUMN public.learning_applications.status IS '处理状态';
COMMENT ON COLUMN public.learning_applications.version IS '申请版本';
COMMENT ON COLUMN public.learning_applications.facts IS '结构化申请事实与提交时引用名称';
COMMENT ON COLUMN public.learning_applications.college_id IS '教师申请的学院';
COMMENT ON COLUMN public.learning_applications.teacher_id IS '任课教师';
COMMENT ON COLUMN public.learning_applications.course_id IS '任课课程';
COMMENT ON COLUMN public.learning_applications.source_cipher IS '学生提交文本原文密文';
COMMENT ON COLUMN public.learning_applications.resubmits_id IS '所重提的原申请';
COMMENT ON COLUMN public.learning_applications.vote_choice IS '申请人此次选择';
COMMENT ON COLUMN public.learning_applications.vote_state IS '申请投票处理状态';
COMMENT ON COLUMN public.learning_applications.vote_seq IS '此次本人操作序号';
COMMENT ON COLUMN public.learning_applications.submitted_at IS '提交时间';
COMMENT ON COLUMN public.learning_applications.submit_key IS '提交幂等键摘要';
COMMENT ON COLUMN public.learning_applications.submit_hash IS '规范提交摘要';
COMMENT ON COLUMN public.learning_applications.decided_at IS '决定时间';
COMMENT ON COLUMN public.learning_applications.reviewer_id IS '审核人员';
COMMENT ON COLUMN public.learning_applications.decision_key IS '本次审核幂等键摘要';
COMMENT ON COLUMN public.learning_applications.decision_hash IS '审核请求摘要';
COMMENT ON COLUMN public.learning_applications.reason_cipher IS '私有驳回原因密文';
COMMENT ON COLUMN public.learning_applications.outcome IS '收录方式';
COMMENT ON COLUMN public.learning_applications.target_id IS '已收录对象标识';
COMMENT ON COLUMN public.learning_applications.filled_fields IS '实际补齐的教学字段';
COMMENT ON COLUMN public.learning_applications.text_review_state IS '微信文本人工复核状态';
COMMENT ON COLUMN public.learning_applications.text_reviewer_id IS '文本复核人';
COMMENT ON COLUMN public.learning_applications.text_reviewed_at IS '文本人工复核时间';
COMMENT ON COLUMN public.learning_applications.text_review_key IS '文本复核幂等键摘要';
COMMENT ON COLUMN public.learning_applications.text_review_hash IS '文本复核请求摘要';
ALTER TABLE public.learning_applications ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.learning_applications FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.learning_applications USING (true) WITH CHECK (true);
REVOKE ALL ON public.learning_applications FROM PUBLIC;

CREATE TABLE public.learning_style_intents (
    account_id uuid NOT NULL REFERENCES public.accounts(id),
    teacher_id uuid NOT NULL REFERENCES public.learning_teachers(id),
    course_id uuid NOT NULL REFERENCES public.learning_courses(id),
    seq bigint NOT NULL CHECK (seq>0),
    PRIMARY KEY (account_id,teacher_id,course_id)
);
COMMENT ON TABLE public.learning_style_intents IS '本人开课风格选择的操作顺序';
COMMENT ON COLUMN public.learning_style_intents.account_id IS '选择账号';
COMMENT ON COLUMN public.learning_style_intents.teacher_id IS '授课教师';
COMMENT ON COLUMN public.learning_style_intents.course_id IS '授课课程';
COMMENT ON COLUMN public.learning_style_intents.seq IS '最后确认的本人操作序号';
ALTER TABLE public.learning_style_intents ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.learning_style_intents FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.learning_style_intents USING (true) WITH CHECK (true);
REVOKE ALL ON public.learning_style_intents FROM PUBLIC;

CREATE UNIQUE INDEX learning_one_pending_pair ON public.learning_applications(applicant_id,teacher_id,course_id) WHERE kind='offering' AND status='pending';
CREATE INDEX learning_applications_mine ON public.learning_applications(applicant_id,submitted_at DESC,id DESC);
CREATE INDEX learning_applications_queue ON public.learning_applications(status,kind,submitted_at DESC,id DESC);
CREATE INDEX learning_teachers_exact_name ON public.learning_teachers(translate(name,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz'));
CREATE INDEX learning_courses_exact_name ON public.learning_courses(translate(name,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz'));
