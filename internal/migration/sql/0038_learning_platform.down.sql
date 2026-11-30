DROP FUNCTION public.learning_style_summary(uuid);
ALTER TABLE public.resource_materials DROP COLUMN offering_id, DROP COLUMN course_id, DROP COLUMN kind;
DROP TABLE public.learning_style_votes, public.learning_entry_categories, public.learning_entries,
    public.learning_offerings, public.learning_courses, public.learning_teachers, public.learning_colleges;
ALTER TABLE public.resource_categories NO FORCE ROW LEVEL SECURITY;
DELETE FROM public.resource_categories WHERE id BETWEEN '38a00000-0000-4000-8000-000000000001' AND '38a00000-0000-4000-8000-000000000009';
ALTER TABLE public.resource_categories FORCE ROW LEVEL SECURITY;
ALTER TABLE public.resource_categories DROP COLUMN is_course;
DELETE FROM public.resource_feedback WHERE kind IS NULL;
ALTER TABLE public.resource_feedback ALTER COLUMN kind SET NOT NULL;
CREATE OR REPLACE FUNCTION public.resource_feedback_summary(ids uuid[])
RETURNS TABLE(resource_id uuid,kind text,count bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,public AS $$
    SELECT f.resource_id,f.kind,count(*) FROM public.resource_feedback f
    JOIN public.accounts a ON a.id=f.account_id AND a.lifecycle='active'
    JOIN public.resource_materials r ON r.id=f.resource_id AND r.content_version=f.content_version
    WHERE f.resource_id=ANY(ids) GROUP BY f.resource_id,f.kind
$$;
