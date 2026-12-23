-- 持久到期扫描不读取投递密文。每个任务仅提醒愿主一次，改稿和补偿不重复提醒。
CREATE INDEX task_box_notice_due ON public.task_box_entries(visible_from,id)
    WHERE type='task' AND status='approved' AND notified_at IS NULL;
CREATE UNIQUE INDEX task_box_notice_once ON public.notifications(recipient_id,target_ref)
    WHERE type='task_box_opened';
