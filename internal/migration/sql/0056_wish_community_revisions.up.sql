ALTER TABLE public.wishes
  ADD COLUMN revision_content_version bigint CHECK (revision_content_version > current_content_version),
  ADD COLUMN agreement_since_version bigint CHECK (agreement_since_version > 0 AND agreement_since_version <= current_content_version);
COMMENT ON COLUMN public.wishes.revision_content_version IS '有应愿心愿的独立改稿，审核通过前保留当前已审内容';
COMMENT ON COLUMN public.wishes.agreement_since_version IS '既有应愿仍适用的最早正文版本，区间内改稿保持原约定';
