DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM public.anonymous_code_watermark WHERE generation>0) THEN
    RAISE EXCEPTION '数据库已经分配过匿名编码，须保留恢复水位';
  END IF;
END;
$$;

DROP TABLE public.anonymous_code_watermark;
ALTER TABLE public.accounts
  DROP CONSTRAINT accounts_anonymous_allocation_complete, DROP COLUMN anonymous_code_generation;
