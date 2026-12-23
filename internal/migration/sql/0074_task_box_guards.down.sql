DROP INDEX public.task_box_image_gc;
DROP TRIGGER task_box_entry_guard ON public.task_box_entries;
DROP FUNCTION public.guard_task_box_entry();
ALTER TABLE public.task_box_entries DROP COLUMN image_refs;
