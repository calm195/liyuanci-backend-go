UPDATE public.command_receipts
SET lifecycle_bound = true
WHERE actor_kind = 'admin'
  AND command_kind = 'POST /api/v1/admin/home/banners'
  AND NOT lifecycle_bound;
