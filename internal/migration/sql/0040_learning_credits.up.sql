ALTER TABLE public.learning_courses
    ADD COLUMN credits integer CHECK (credits >= 1),
    ADD COLUMN credit_category text CHECK (credit_category IS NULL OR
        (type = 'general_elective' AND credit_category IN ('humanities','science','arts')));
COMMENT ON COLUMN public.learning_courses.credits IS '课程学分，未知为空';
COMMENT ON COLUMN public.learning_courses.credit_category IS '通选课学分类别';

ALTER TABLE public.learning_applications
    ADD COLUMN offering_id uuid REFERENCES public.learning_offerings(id),
    ADD COLUMN credit_decision jsonb,
    ADD CONSTRAINT learning_application_offering_anchor CHECK (offering_id IS NULL OR kind='offering'),
    ADD CONSTRAINT learning_application_credit_decision CHECK (credit_decision IS NULL OR
        (kind='course_credit' AND status='approved' AND target_id=course_id AND jsonb_typeof(credit_decision)='object'));
COMMENT ON COLUMN public.learning_applications.offering_id IS '补充教学信息时锁定的原开课';
COMMENT ON COLUMN public.learning_applications.credit_decision IS '审核采纳学分前的正式值及实际修改字段';

ALTER TABLE public.learning_applications
    DROP CONSTRAINT learning_applications_kind_check,
    DROP CONSTRAINT learning_applications_outcome_check,
    DROP CONSTRAINT learning_applications_check1,
    DROP CONSTRAINT learning_applications_check2,
    DROP CONSTRAINT learning_applications_check3,
    DROP CONSTRAINT learning_applications_check4,
    ADD CONSTRAINT learning_applications_kind_check CHECK (kind IN ('teacher','course','offering','course_credit')),
    ADD CONSTRAINT learning_applications_outcome_check CHECK (outcome IN ('created','filled','existing','updated')),
    ADD CONSTRAINT learning_applications_check1 CHECK (kind NOT IN ('offering','course_credit') OR text_review_state='none'),
    ADD CONSTRAINT learning_applications_check2 CHECK (NOT (facts ? 'name') AND NOT (facts ? 'note') AND (kind IN ('offering','course_credit') OR source_cipher IS NOT NULL)),
    ADD CONSTRAINT learning_applications_check3 CHECK (CASE kind
        WHEN 'teacher' THEN facts ? 'college_id' AND facts->>'college_id'=college_id::text
        WHEN 'course' THEN facts ? 'type' AND facts->>'type' IN ('general_elective','professional_required','professional_elective')
        WHEN 'offering' THEN facts ?& ARRAY['teacher_id','course_id']
            AND facts->>'teacher_id'=teacher_id::text AND facts->>'course_id'=course_id::text
        WHEN 'course_credit' THEN facts ?& ARRAY['course_id','course_version','course_name','course_type','base','changes']
            AND facts->>'course_id'=course_id::text AND jsonb_typeof(facts->'base')='object'
            AND jsonb_typeof(facts->'changes')='object' AND facts->'changes'<>'{}'::jsonb
            AND ((facts->'changes') - ARRAY['credits','credit_category'])='{}'::jsonb
            AND (NOT (facts->'changes' ? 'credits') OR facts->'changes'->'credits'='null'::jsonb OR
                (jsonb_typeof(facts->'changes'->'credits')='number' AND (facts->'changes'->>'credits') ~ '^[1-9][0-9]{0,9}$'
                AND (facts->'changes'->>'credits')::numeric <= 2147483647))
            AND (NOT (facts->'changes' ? 'credit_category') OR (facts->>'course_type'='general_elective'
                AND (facts->'changes'->'credit_category'='null'::jsonb OR facts->'changes'->>'credit_category' IN ('humanities','science','arts'))))
        ELSE false END),
    ADD CONSTRAINT learning_applications_check4 CHECK ((kind='teacher' AND college_id IS NOT NULL AND course_id IS NULL AND teacher_id IS NULL) OR (kind='course' AND num_nonnulls(college_id,course_id,teacher_id)=0) OR (kind='offering' AND college_id IS NULL AND course_id IS NOT NULL AND teacher_id IS NOT NULL) OR (kind='course_credit' AND course_id IS NOT NULL AND teacher_id IS NULL AND college_id IS NULL));
