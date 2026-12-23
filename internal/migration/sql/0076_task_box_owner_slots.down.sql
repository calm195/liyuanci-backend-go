DROP TRIGGER sync_box_owner_slot ON public.wishes;
DROP FUNCTION public.sync_box_owner_slot();
DROP VIEW public.active_box_wishes;
DROP INDEX public.wish_box_owner;
DROP TABLE public.task_box_owner_slots;
ALTER TABLE public.task_box_entries DROP COLUMN sealed_preview_version;
