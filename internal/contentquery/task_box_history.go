package contentquery

import "time"

// TaskBoxHistoryWindow 将本人任务和回复放入评论历史的同一截止点及键集排序。
type TaskBoxHistoryWindow struct {
	Actor, AfterID         string
	Now, Cutoff, After     time.Time
	Rank, AfterRank, Limit int
}

// TaskBoxHistoryRow 仅包含公开任务或其公开回复的当前版本，定位统一指向任务楼。
type TaskBoxHistoryRow struct {
	ID, WishID, TaskID, Body string
	Version, Revision        int64
	CreatedAt                time.Time
}

// TaskBoxRootScope 在开盒提醒和本人评论历史中共用心愿与根楼的公开资格。
// 调用者必须约束 e.status：提醒仅取已批准任务，回复历史可保留已撤回楼的定位。
const TaskBoxRootScope = `
 FROM public.task_box_entries e
 JOIN public.wishes w ON w.id=e.wish_id
 JOIN public.task_box_events b ON b.id=w.task_box_event_id
 JOIN public.wish_versions v ON v.wish_id=w.id AND v.content_version=w.current_content_version
 JOIN public.accounts owner ON owner.id=w.owner_id AND owner.lifecycle='active'
 JOIN public.accounts sender ON sender.id=e.author_id AND sender.lifecycle='active'
 JOIN public.content_registry r ON r.kind='wish' AND r.entity_id=w.id AND r.author_id=w.owner_id AND r.content_version=w.current_content_version
 JOIN public.moderation_tasks t ON t.id=v.review_task_id AND t.content_id=r.id AND t.content_version=w.current_content_version
 WHERE e.type='task' AND e.screening='clear' AND e.author_id<>w.owner_id
 AND e.visible_from<=statement_timestamp() AND b.opens_at<=statement_timestamp()
 AND w.state='published' AND w.published_at IS NOT NULL AND w.draft_deleted_at IS NULL AND NOT w.operational_hidden
 AND (owner.verification='verified' OR v.verification_waiver_version IS NOT NULL)
 AND v.moderation_status='approved' AND v.public_body IS NOT NULL AND r.status='approved'
 AND v.school_detection_state='completed' AND r.school_detection_state='completed'
 AND v.school_detection_version<>'pending' AND v.school_detection_version=r.school_detection_version
 AND v.school_related=r.school_related AND (NOT v.school_related OR t.reviewer_id IS NOT NULL)
 AND t.status='approved' AND t.decision='approved' AND t.subject_epoch=owner.auth_epoch
 AND t.restriction_epoch=w.restriction_epoch
 AND t.hold_epoch=COALESCE((SELECT max(h.hold_epoch) FROM public.privacy_holds h WHERE h.target_kind='wish' AND h.target_id=w.id),0)
 AND NOT EXISTS(SELECT 1 FROM public.privacy_holds h WHERE h.target_kind='wish' AND h.target_id=w.id AND h.status='active')
 AND NOT EXISTS(SELECT 1 FROM public.content_restrictions x JOIN public.content_registry c ON c.id=x.content_id WHERE c.kind='wish' AND c.entity_id=w.id AND x.active)
 AND NOT EXISTS(SELECT 1 FROM public.penalties p WHERE p.account_id IN (e.author_id,w.owner_id)
   AND p.action_kind IN ('mute','ban') AND p.revoked_at IS NULL AND p.starts_at<=statement_timestamp()
   AND (p.ends_at IS NULL OR p.ends_at>statement_timestamp()))
 AND NOT EXISTS(SELECT 1 FROM public.blocks bl WHERE (bl.owner_id=e.author_id AND bl.target_id=w.owner_id)
   OR (bl.owner_id=w.owner_id AND bl.target_id=e.author_id))
 AND (e.nickname_version IS NULL OR EXISTS(SELECT 1 FROM public.whisper_nickname_versions n
   WHERE n.account_id=e.author_id AND n.nickname_version=e.nickname_version
   AND n.review_state='approved' AND n.revoked_at IS NULL AND n.public_label IS NOT NULL
   AND NOT EXISTS(SELECT 1 FROM public.content_restrictions x WHERE x.content_id=n.content_registry_id AND x.active)
   AND NOT EXISTS(SELECT 1 FROM public.privacy_holds h WHERE h.target_kind='whisper_nickname' AND h.target_id=n.content_registry_id AND h.status='active')))`
