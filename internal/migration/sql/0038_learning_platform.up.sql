CREATE TABLE public.learning_colleges (
    id uuid PRIMARY KEY,
    name text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    enabled boolean NOT NULL,
    version bigint NOT NULL CHECK (version BETWEEN 1 AND 9007199254740991),
    UNIQUE (name)
);
COMMENT ON TABLE public.learning_colleges IS '学院名录';
COMMENT ON COLUMN public.learning_colleges.id IS '稳定标识';
COMMENT ON COLUMN public.learning_colleges.name IS '展示名称';
COMMENT ON COLUMN public.learning_colleges.enabled IS '是否启用';
COMMENT ON COLUMN public.learning_colleges.version IS '并发版本';

CREATE TABLE public.learning_teachers (
    id uuid PRIMARY KEY,
    name text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    college_id uuid NOT NULL REFERENCES public.learning_colleges(id),
    enabled boolean NOT NULL,
    version bigint NOT NULL CHECK (version BETWEEN 1 AND 9007199254740991)
);
COMMENT ON TABLE public.learning_teachers IS '教师名录';
COMMENT ON COLUMN public.learning_teachers.id IS '稳定标识';
COMMENT ON COLUMN public.learning_teachers.name IS '展示名称';
COMMENT ON COLUMN public.learning_teachers.college_id IS '所属学院';
COMMENT ON COLUMN public.learning_teachers.enabled IS '是否启用';
COMMENT ON COLUMN public.learning_teachers.version IS '并发版本';

CREATE TABLE public.learning_courses (
    id uuid PRIMARY KEY,
    name text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    type text NOT NULL CHECK (type IN ('general_elective','professional_required','professional_elective')),
    enabled boolean NOT NULL,
    version bigint NOT NULL CHECK (version BETWEEN 1 AND 9007199254740991)
);
COMMENT ON TABLE public.learning_courses IS '学习课程';
COMMENT ON COLUMN public.learning_courses.id IS '稳定标识';
COMMENT ON COLUMN public.learning_courses.name IS '展示名称';
COMMENT ON COLUMN public.learning_courses.type IS '课程类型';
COMMENT ON COLUMN public.learning_courses.enabled IS '是否启用';
COMMENT ON COLUMN public.learning_courses.version IS '并发版本';

CREATE TABLE public.learning_offerings (
    id uuid PRIMARY KEY,
    teacher_id uuid NOT NULL REFERENCES public.learning_teachers(id),
    course_id uuid NOT NULL REFERENCES public.learning_courses(id),
    style text CHECK (style IN ('strict','balanced','relaxed')),
    classroom_weeks integer CHECK (classroom_weeks >= 0),
    lab_weeks integer CHECK (lab_weeks >= 0),
    regular integer CHECK (regular BETWEEN 0 AND 100),
    exam integer CHECK (exam BETWEEN 0 AND 100),
    paper integer CHECK (paper BETWEEN 0 AND 100),
    lab integer CHECK (lab BETWEEN 0 AND 100),
    enabled boolean NOT NULL,
    version bigint NOT NULL CHECK (version BETWEEN 1 AND 9007199254740991),
    UNIQUE (course_id,teacher_id),
    UNIQUE (id,course_id),
    CHECK (num_nonnulls(regular,exam,paper,lab)=0 OR (num_nonnulls(regular,exam,paper,lab)=4 AND regular+exam+paper+lab=100))
);
COMMENT ON TABLE public.learning_offerings IS '教师当前开课安排';
COMMENT ON COLUMN public.learning_offerings.id IS '稳定标识';
COMMENT ON COLUMN public.learning_offerings.teacher_id IS '任课教师';
COMMENT ON COLUMN public.learning_offerings.course_id IS '所属课程';
COMMENT ON COLUMN public.learning_offerings.style IS '运营登记风格';
COMMENT ON COLUMN public.learning_offerings.classroom_weeks IS '课室周数';
COMMENT ON COLUMN public.learning_offerings.lab_weeks IS '实验周数';
COMMENT ON COLUMN public.learning_offerings.regular IS '平时占比';
COMMENT ON COLUMN public.learning_offerings.exam IS '考试占比';
COMMENT ON COLUMN public.learning_offerings.paper IS '论文占比';
COMMENT ON COLUMN public.learning_offerings.lab IS '实验占比';
COMMENT ON COLUMN public.learning_offerings.enabled IS '是否启用';
COMMENT ON COLUMN public.learning_offerings.version IS '并发版本';

CREATE TABLE public.learning_entries (
    id uuid PRIMARY KEY,
    name text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    code text UNIQUE NOT NULL,
    group_code text NOT NULL,
    entry_type text NOT NULL CHECK (entry_type IN ('guide','list','quick')),
    sort_order integer NOT NULL CHECK (sort_order BETWEEN 0 AND 9999),
    draft_guide jsonb,
    guide jsonb,
    enabled boolean NOT NULL,
    version bigint NOT NULL CHECK (version BETWEEN 1 AND 9007199254740991)
);
COMMENT ON TABLE public.learning_entries IS '学习专题及快捷分区';
COMMENT ON COLUMN public.learning_entries.id IS '稳定标识';
COMMENT ON COLUMN public.learning_entries.name IS '展示名称';
COMMENT ON COLUMN public.learning_entries.code IS '固定入口代码';
COMMENT ON COLUMN public.learning_entries.group_code IS '所属分组';
COMMENT ON COLUMN public.learning_entries.entry_type IS '入口类型';
COMMENT ON COLUMN public.learning_entries.sort_order IS '排序';
COMMENT ON COLUMN public.learning_entries.draft_guide IS '编辑中的指南';
COMMENT ON COLUMN public.learning_entries.guide IS '已发布指南';
COMMENT ON COLUMN public.learning_entries.enabled IS '是否启用';
COMMENT ON COLUMN public.learning_entries.version IS '并发版本';

CREATE TABLE public.learning_entry_categories (
    entry_id uuid NOT NULL REFERENCES public.learning_entries(id),
    category_id uuid NOT NULL REFERENCES public.resource_categories(id),
    PRIMARY KEY (entry_id,category_id)
);
COMMENT ON TABLE public.learning_entry_categories IS '学习入口所含资料分类';
COMMENT ON COLUMN public.learning_entry_categories.entry_id IS '所属入口';
COMMENT ON COLUMN public.learning_entry_categories.category_id IS '关联分类';

CREATE TABLE public.learning_style_votes (
    offering_id uuid NOT NULL REFERENCES public.learning_offerings(id),
    account_id uuid NOT NULL REFERENCES public.accounts(id),
    style text CHECK (style IN ('strict','balanced','relaxed')),
    version bigint NOT NULL CHECK (version BETWEEN 1 AND 9007199254740991),
    PRIMARY KEY (offering_id,account_id)
);
COMMENT ON TABLE public.learning_style_votes IS '学生开课风格评价';
COMMENT ON COLUMN public.learning_style_votes.offering_id IS '开课标识';
COMMENT ON COLUMN public.learning_style_votes.account_id IS '学生标识';
COMMENT ON COLUMN public.learning_style_votes.style IS '当前选择，空表示撤销';
COMMENT ON COLUMN public.learning_style_votes.version IS '并发版本';

ALTER TABLE public.resource_categories ADD COLUMN is_course boolean NOT NULL DEFAULT false;
COMMENT ON COLUMN public.resource_categories.is_course IS '课程资料专用分类';
CREATE UNIQUE INDEX resource_categories_course ON public.resource_categories(is_course) WHERE is_course;
ALTER TABLE public.resource_materials
    ADD COLUMN course_id uuid REFERENCES public.learning_courses(id),
    ADD COLUMN offering_id uuid,
    ADD COLUMN kind text CHECK (kind IN ('courseware','notes','midterm_exam','final_exam','other')),
    ADD CONSTRAINT resource_learning_scope CHECK ((course_id IS NULL AND kind IS NULL AND offering_id IS NULL) OR (course_id IS NOT NULL AND kind IS NOT NULL)),
    ADD CONSTRAINT resource_offering_course FOREIGN KEY (offering_id,course_id) REFERENCES public.learning_offerings(id,course_id);
COMMENT ON COLUMN public.resource_materials.course_id IS '课程资料所属课程';
COMMENT ON COLUMN public.resource_materials.offering_id IS '教师专属资料所属开课';
COMMENT ON COLUMN public.resource_materials.kind IS '课程资料用途';
CREATE INDEX resource_course_kind_page ON public.resource_materials(course_id,kind,created_at DESC,id DESC) WHERE course_id IS NOT NULL;
CREATE INDEX resource_offering_kind_page ON public.resource_materials(offering_id,kind,created_at DESC,id DESC) WHERE offering_id IS NOT NULL;
CREATE INDEX learning_offerings_teacher ON public.learning_offerings(teacher_id,course_id);
CREATE INDEX learning_teachers_college ON public.learning_teachers(college_id,id);
CREATE INDEX learning_categories_entry ON public.learning_entry_categories(category_id,entry_id);
CREATE INDEX learning_votes_account ON public.learning_style_votes(account_id);
ALTER TABLE public.resource_feedback ALTER COLUMN kind DROP NOT NULL;
CREATE OR REPLACE FUNCTION public.resource_feedback_summary(ids uuid[])
RETURNS TABLE(resource_id uuid, kind text, count bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,public AS $$
    SELECT f.resource_id,f.kind,count(*) FROM public.resource_feedback f
    JOIN public.accounts a ON a.id=f.account_id AND a.lifecycle='active'
    JOIN public.resource_materials r ON r.id=f.resource_id AND r.content_version=f.content_version
    WHERE f.resource_id=ANY(ids) AND f.kind IS NOT NULL GROUP BY f.resource_id,f.kind
$$;

-- 旧开发库若已有同名普通分类，沿用其 ID 并建立入口引用。
ALTER TABLE public.resource_categories NO FORCE ROW LEVEL SECURITY;
INSERT INTO public.resource_categories(id,name,name_key,sort_order,enabled,version,created_at,updated_at,is_course) VALUES
    ('38a00000-0000-4000-8000-000000000001','课程','课程',0,true,1,now(),now(),true),
    ('38a00000-0000-4000-8000-000000000002','评优资格','评优资格',1,true,1,now(),now(),false),
    ('38a00000-0000-4000-8000-000000000003','评优材料','评优材料',2,true,1,now(),now(),false),
    ('38a00000-0000-4000-8000-000000000004','保研资格','保研资格',3,true,1,now(),now(),false),
    ('38a00000-0000-4000-8000-000000000005','考研资料','考研资料',4,true,1,now(),now(),false),
    ('38a00000-0000-4000-8000-000000000006','国考','国考',5,true,1,now(),now(),false),
    ('38a00000-0000-4000-8000-000000000007','省考','省考',6,true,1,now(),now(),false),
    ('38a00000-0000-4000-8000-000000000008','四六级','四六级',7,true,1,now(),now(),false),
    ('38a00000-0000-4000-8000-000000000009','入伍','入伍',8,true,1,now(),now(),false)
ON CONFLICT (name_key) DO UPDATE SET is_course=EXCLUDED.is_course, enabled=true;
INSERT INTO public.learning_entries(id,name,code,group_code,entry_type,sort_order,enabled,version) VALUES
    ('38b00000-0000-4000-8000-000000000001','评优资格','award_eligibility','award','guide',0,true,1),
    ('38b00000-0000-4000-8000-000000000002','评优材料','award_materials','award','list',1,true,1),
    ('38b00000-0000-4000-8000-000000000003','保研资格','recommendation_eligibility','postgraduate','guide',2,true,1),
    ('38b00000-0000-4000-8000-000000000004','考研资料','postgrad_materials','postgraduate','list',3,true,1),
    ('38b00000-0000-4000-8000-000000000005','国考','national_exam','civil_service','list',4,true,1),
    ('38b00000-0000-4000-8000-000000000006','省考','provincial_exam','civil_service','list',5,true,1),
    ('38b00000-0000-4000-8000-000000000007','四六级','cet','quick','quick',6,true,1),
    ('38b00000-0000-4000-8000-000000000008','考研保研','postgrad','quick','quick',7,true,1),
    ('38b00000-0000-4000-8000-000000000009','考公','civil_service','quick','quick',8,true,1),
    ('38b00000-0000-4000-8000-000000000010','入伍','enlistment','quick','quick',9,true,1);
INSERT INTO public.learning_entry_categories(entry_id,category_id)
SELECT e.id,c.id FROM (VALUES
    ('award_eligibility','评优资格'),
    ('award_materials','评优材料'),
    ('recommendation_eligibility','保研资格'),
    ('postgrad_materials','考研资料'),
    ('national_exam','国考'),
    ('provincial_exam','省考'),
    ('cet','四六级'),
    ('postgrad','保研资格'),
    ('postgrad','考研资料'),
    ('civil_service','国考'),
    ('civil_service','省考'),
    ('enlistment','入伍')
) AS binding(code,name_key)
JOIN public.learning_entries e ON e.code=binding.code
JOIN public.resource_categories c ON c.name_key=binding.name_key;
ALTER TABLE public.resource_categories FORCE ROW LEVEL SECURITY;

ALTER TABLE public.learning_colleges ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.learning_colleges FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.learning_colleges USING (true) WITH CHECK (true);
REVOKE ALL ON public.learning_colleges FROM PUBLIC;

ALTER TABLE public.learning_teachers ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.learning_teachers FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.learning_teachers USING (true) WITH CHECK (true);
REVOKE ALL ON public.learning_teachers FROM PUBLIC;

ALTER TABLE public.learning_courses ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.learning_courses FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.learning_courses USING (true) WITH CHECK (true);
REVOKE ALL ON public.learning_courses FROM PUBLIC;

ALTER TABLE public.learning_offerings ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.learning_offerings FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.learning_offerings USING (true) WITH CHECK (true);
REVOKE ALL ON public.learning_offerings FROM PUBLIC;

ALTER TABLE public.learning_entries ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.learning_entries FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.learning_entries USING (true) WITH CHECK (true);
REVOKE ALL ON public.learning_entries FROM PUBLIC;

ALTER TABLE public.learning_entry_categories ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.learning_entry_categories FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.learning_entry_categories USING (true) WITH CHECK (true);
REVOKE ALL ON public.learning_entry_categories FROM PUBLIC;

ALTER TABLE public.learning_style_votes ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.learning_style_votes FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.learning_style_votes USING (true) WITH CHECK (true);
REVOKE ALL ON public.learning_style_votes FROM PUBLIC;

-- 仅替换仍沿用旧默认值的反馈标签，字典的其他维护记录不受影响。
ALTER TABLE public.display_dictionaries NO FORCE ROW LEVEL SECURITY;
ALTER TABLE public.display_dictionary_items NO FORCE ROW LEVEL SECURITY;
WITH advanced AS (
    UPDATE public.display_dictionaries SET version=version+1 WHERE id=1 AND EXISTS (
        SELECT 1 FROM public.display_dictionary_items WHERE type='resource_feedback' AND code='valid' AND label='有用')
    RETURNING version
)
UPDATE public.display_dictionary_items SET label='有效',version=advanced.version
FROM advanced WHERE type='resource_feedback' AND code='valid' AND label='有用';
ALTER TABLE public.display_dictionary_items FORCE ROW LEVEL SECURITY;
ALTER TABLE public.display_dictionaries FORCE ROW LEVEL SECURITY;

-- 对学生只开放按开课聚合的三类数字；本人选择在主体隔离行中单独查询。
CREATE FUNCTION public.learning_style_summary(target uuid) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,public AS $$
    SELECT jsonb_build_object(
        'strict',count(*) FILTER (WHERE v.style='strict'),
        'balanced',count(*) FILTER (WHERE v.style='balanced'),
        'relaxed',count(*) FILTER (WHERE v.style='relaxed')
    ) FROM public.learning_style_votes v
    JOIN public.accounts a ON a.id=v.account_id AND a.lifecycle='active'
    WHERE v.offering_id=target
$$;
COMMENT ON FUNCTION public.learning_style_summary(uuid) IS '汇总当前开课仍活跃学生的三类风格评价';
