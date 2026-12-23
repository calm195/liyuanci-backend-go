-- 老版反馈的附件仅存在密文中。NULL 表示尚无可供清理进程使用的引用索引。
ALTER TABLE public.task_box_entries ADD COLUMN image_refs jsonb;
COMMENT ON COLUMN public.task_box_entries.image_refs IS '反馈所附的 0 至 3 个同楼同版图片标识，旧版密文未建索引时为空';
ALTER TABLE public.task_box_entries ADD CONSTRAINT task_box_image_refs_check CHECK
    (image_refs IS NULL OR (type='feedback' AND jsonb_typeof(image_refs)='array' AND jsonb_array_length(image_refs)<=3));

-- 校验新增引用及改绑。只改变审核或撤回状态时不得阻断旧版的清理操作。
CREATE FUNCTION public.guard_task_box_entry() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    parent public.task_box_entries%ROWTYPE;
    owner uuid;
    found_images integer;
BEGIN
    IF TG_OP='UPDATE' THEN
        IF (NEW.type, NEW.wish_id, NEW.author_id, NEW.parent_id, NEW.parent_version)
        IS DISTINCT FROM (OLD.type, OLD.wish_id, OLD.author_id, OLD.parent_id, OLD.parent_version) THEN
            RAISE EXCEPTION '不可改绑任务盒内容' USING ERRCODE='23514';
        END IF;
        IF NEW.image_refs IS NOT DISTINCT FROM OLD.image_refs THEN
            RETURN NEW;
        END IF;
    END IF;
    SELECT owner_id INTO owner FROM public.wishes WHERE id=NEW.wish_id AND task_box_event_id IS NOT NULL;
    IF owner IS NULL OR (NEW.type='task' AND NEW.author_id=owner)
       OR (NEW.type IN ('image','feedback') AND NEW.author_id<>owner) THEN
        RAISE EXCEPTION '任务盒主体不符' USING ERRCODE='23514';
    END IF;
    IF NEW.parent_id IS NOT NULL THEN
        SELECT * INTO parent FROM public.task_box_entries WHERE id=NEW.parent_id AND wish_id=NEW.wish_id;
        IF NOT FOUND OR parent.revision<>NEW.parent_version OR
           NOT (parent.type='task' OR (NEW.type='report' AND parent.type IN ('reply','feedback'))) THEN
            RAISE EXCEPTION '任务盒楼层或版本不符' USING ERRCODE='23514';
        END IF;
    END IF;
    IF NEW.image_refs IS NOT NULL THEN
        SELECT count(*) INTO found_images FROM public.task_box_entries AS i
        WHERE i.id IN (SELECT value::uuid FROM jsonb_array_elements_text(NEW.image_refs))
        AND i.type='image' AND i.status='approved' AND i.parent_id=NEW.parent_id
        AND i.parent_version=NEW.parent_version AND i.author_id=NEW.author_id;
        IF found_images<>jsonb_array_length(NEW.image_refs) THEN
            RAISE EXCEPTION '反馈图片不属于本任务或重复' USING ERRCODE='23514';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER task_box_entry_guard BEFORE INSERT OR UPDATE ON public.task_box_entries
FOR EACH ROW EXECUTE FUNCTION public.guard_task_box_entry();
CREATE INDEX task_box_image_gc ON public.task_box_entries(created_at,id) WHERE type='image' AND status='approved';
