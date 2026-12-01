-- 含新版业务数据时由运维保留兼容服务和扩展库，禁止静默擦除课程学分与申请。
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.learning_courses WHERE credits IS NOT NULL OR credit_category IS NOT NULL)
        OR EXISTS (SELECT 1 FROM public.learning_applications WHERE kind='course_credit' OR offering_id IS NOT NULL
            OR facts ?| ARRAY['credits','credit_category']) THEN
        RAISE EXCEPTION '数据库已有新版学习数据，请保留兼容结构';
    END IF;
END $$;
ALTER TABLE public.learning_applications
    DROP CONSTRAINT learning_applications_kind_check,
    DROP CONSTRAINT learning_applications_outcome_check,
    DROP CONSTRAINT learning_applications_check1,
    DROP CONSTRAINT learning_applications_check2,
    DROP CONSTRAINT learning_applications_check3,
    DROP CONSTRAINT learning_applications_check4,
    ADD CONSTRAINT learning_applications_kind_check CHECK (kind IN ('teacher','course','offering')),
    ADD CONSTRAINT learning_applications_outcome_check CHECK (outcome IN ('created','filled','existing')),
    ADD CONSTRAINT learning_applications_check1 CHECK (kind<>'offering' OR text_review_state='none'),
    ADD CONSTRAINT learning_applications_check2 CHECK (NOT (facts ? 'name') AND NOT (facts ? 'note') AND (kind='offering' OR source_cipher IS NOT NULL)),
    ADD CONSTRAINT learning_applications_check3 CHECK (CASE kind
        WHEN 'teacher' THEN facts ? 'college_id' AND facts->>'college_id'=college_id::text
        WHEN 'course' THEN facts ? 'type' AND facts->>'type' IN ('general_elective','professional_required','professional_elective')
        WHEN 'offering' THEN facts ?& ARRAY['teacher_id','course_id']
            AND facts->>'teacher_id'=teacher_id::text AND facts->>'course_id'=course_id::text
        ELSE false END),
    ADD CONSTRAINT learning_applications_check4 CHECK ((kind='teacher' AND college_id IS NOT NULL AND course_id IS NULL AND teacher_id IS NULL) OR (kind='course' AND num_nonnulls(college_id,course_id,teacher_id)=0) OR (kind='offering' AND college_id IS NULL AND course_id IS NOT NULL AND teacher_id IS NOT NULL));

ALTER TABLE public.learning_applications DROP COLUMN credit_decision, DROP COLUMN offering_id;
ALTER TABLE public.learning_courses DROP COLUMN credit_category, DROP COLUMN credits;
