DELETE FROM public.delivery_attempts
WHERE notification_id IN (SELECT id FROM public.notifications WHERE type = 'feedback_reply');
DELETE FROM public.notifications WHERE type = 'feedback_reply';
DROP INDEX public.notifications_feedback_reply_idx;
DELETE FROM public.command_receipts WHERE result_ref IN (SELECT id FROM public.feedback);
DELETE FROM public.access_audits WHERE subject_ref IN (SELECT id FROM public.feedback);
DROP TABLE public.feedback;
