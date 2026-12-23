-- 回填与撤回、运营隐藏、注销及旧审核写入互斥。旧卡一律保留原授权。
LOCK TABLE public.wishes IN SHARE ROW EXCLUSIVE MODE;
ALTER TABLE public.task_box_entries ADD COLUMN sealed_preview_version integer
    CHECK (sealed_preview_version IS NULL OR (type='task' AND sealed_preview_version=1));
COMMENT ON COLUMN public.task_box_entries.sealed_preview_version IS '投递时确认的封存卡面规则版本，空值沿用原封存约定';

CREATE TABLE public.task_box_owner_slots (
    event_id uuid NOT NULL REFERENCES public.task_box_events(id),
    owner_id uuid NOT NULL REFERENCES public.accounts(id),
    wish_id uuid NOT NULL UNIQUE REFERENCES public.wishes(id) ON DELETE CASCADE,
    PRIMARY KEY (event_id,owner_id)
);
COMMENT ON TABLE public.task_box_owner_slots IS '同一期次同一愿主的在用任务盒代表，存量多盒不合并';
COMMENT ON COLUMN public.task_box_owner_slots.event_id IS '占用的活动期次';
COMMENT ON COLUMN public.task_box_owner_slots.owner_id IS '发起账号';
COMMENT ON COLUMN public.task_box_owner_slots.wish_id IS '当前允许续办的原心愿';
ALTER TABLE public.task_box_owner_slots ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.task_box_owner_slots FORCE ROW LEVEL SECURITY;
CREATE POLICY application_account ON public.task_box_owner_slots USING (true) WITH CHECK (true);
REVOKE ALL ON public.task_box_owner_slots FROM PUBLIC;
CREATE INDEX wish_box_owner ON public.wishes(owner_id,task_box_event_id) WHERE task_box_event_id IS NOT NULL;

CREATE VIEW public.active_box_wishes WITH (security_invoker=true) AS
SELECT task_box_event_id AS event_id, owner_id, id AS wish_id,
    CASE WHEN state='published' THEN 0 WHEN state IN ('pending_review','ready') THEN 1 ELSE 2 END AS priority,
    CASE WHEN state='published' THEN coalesce(first_published_at,published_at) ELSE created_at END AS since
FROM public.wishes
WHERE task_box_event_id IS NOT NULL AND draft_deleted_at IS NULL AND state<>'withdrawn'
    AND NOT (state='published' AND operational_hidden);
COMMENT ON VIEW public.active_box_wishes IS '占位候选，发布优先，其次待审和待发布，撤下即退出';
INSERT INTO public.task_box_owner_slots(event_id,owner_id,wish_id)
SELECT DISTINCT ON (event_id,owner_id) event_id,owner_id,wish_id FROM public.active_box_wishes
ORDER BY event_id,owner_id,priority,since,wish_id;

-- 调用者持有账号锁。首次建稿和恢复靠唯一键兜底，所有批量治理路径均在原事务移交空位。
CREATE FUNCTION public.sync_box_owner_slot() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE was_active boolean := false;
        is_active boolean := false;
BEGIN
    IF TG_OP <> 'INSERT' THEN
        was_active := OLD.task_box_event_id IS NOT NULL AND OLD.draft_deleted_at IS NULL
            AND OLD.state<>'withdrawn' AND NOT (OLD.state='published' AND OLD.operational_hidden);
    END IF;
    IF TG_OP <> 'DELETE' THEN
        is_active := NEW.task_box_event_id IS NOT NULL AND NEW.draft_deleted_at IS NULL
            AND NEW.state<>'withdrawn' AND NOT (NEW.state='published' AND NEW.operational_hidden);
    END IF;
    IF is_active AND NOT was_active THEN
        INSERT INTO public.task_box_owner_slots VALUES(NEW.task_box_event_id,NEW.owner_id,NEW.id);
    ELSIF was_active AND NOT is_active THEN
        DELETE FROM public.task_box_owner_slots WHERE wish_id=OLD.id;
        INSERT INTO public.task_box_owner_slots(event_id,owner_id,wish_id)
        SELECT event_id,owner_id,wish_id FROM public.active_box_wishes
        WHERE event_id=OLD.task_box_event_id AND owner_id=OLD.owner_id
        ORDER BY priority,since,wish_id LIMIT 1 ON CONFLICT DO NOTHING;
    END IF;
    RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION public.sync_box_owner_slot() FROM PUBLIC;
CREATE TRIGGER sync_box_owner_slot AFTER INSERT OR UPDATE OF state,draft_deleted_at,operational_hidden OR DELETE
ON public.wishes FOR EACH ROW EXECUTE FUNCTION public.sync_box_owner_slot();
