DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM public.wishes WHERE revision_content_version IS NOT NULL OR agreement_since_version IS NOT NULL) THEN
    RAISE EXCEPTION '已有心愿改稿或保留应愿，须继续读取兼容结构';
  END IF;
END;
$$;
ALTER TABLE public.wishes DROP COLUMN agreement_since_version, DROP COLUMN revision_content_version;
