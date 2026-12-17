-- 未移交的直传清单不能随回退丢弃。
DO $$
BEGIN
    IF EXISTS (SELECT FROM public.student_media_reservations) THEN
        RAISE EXCEPTION '仍有学生直传预约，拒绝丢弃归属';
    END IF;
END $$;
DROP TABLE public.student_media_reservations;
ALTER TABLE public.deletion_jobs DROP COLUMN recovery_round;
