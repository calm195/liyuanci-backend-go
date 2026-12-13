ALTER TABLE public.accounts
  ADD COLUMN anonymous_code_generation bigint CHECK (anonymous_code_generation >= 1);
UPDATE public.accounts SET anonymous_code_generation=1 WHERE anonymous_code IS NOT NULL;
ALTER TABLE public.accounts
  ADD CONSTRAINT accounts_anonymous_allocation_complete
  CHECK ((anonymous_code IS NULL) = (anonymous_code_generation IS NULL));
COMMENT ON COLUMN public.accounts.anonymous_code_generation IS '分配当前匿名码的数据库代次；同匿名码随注销清除';

CREATE TABLE public.anonymous_code_watermark (
  id smallint PRIMARY KEY CHECK (id=1),
  generation bigint NOT NULL CHECK (generation>=0)
);
COMMENT ON TABLE public.anonymous_code_watermark IS '固定匿名码分配水位，数据库恢复后须达到独立记录的已展示水位';
COMMENT ON COLUMN public.anonymous_code_watermark.id IS '水位单例主键';
COMMENT ON COLUMN public.anonymous_code_watermark.generation IS '最近一次已提交分配的代次，注销后仍保留';
INSERT INTO public.anonymous_code_watermark
VALUES (1,CASE WHEN EXISTS(SELECT 1 FROM public.accounts WHERE anonymous_code IS NOT NULL) THEN 1 ELSE 0 END);
ALTER TABLE public.anonymous_code_watermark ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.anonymous_code_watermark FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.anonymous_code_watermark USING (true) WITH CHECK (true);
