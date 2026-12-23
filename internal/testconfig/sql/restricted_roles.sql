-- 仅由专用数据库管理员显式执行；只建立无登录权限组，不创建账号或口令。
DO $$
DECLARE role_name text;
BEGIN
    FOREACH role_name IN ARRAY ARRAY['liyuanci_migrator', 'liyuanci_api', 'liyuanci_worker', 'liyuanci_identity_maintenance', 'liyuanci_admin_api', 'liyuanci_admin_maintenance', 'liyuanci_domain_worker', 'liyuanci_privacy_maintenance', 'liyuanci_evidence_reader', 'liyuanci_evidence_writer', 'liyuanci_evidence_purger', 'liyuanci_crisis_api', 'liyuanci_evidence_delete_api'] LOOP
        IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = role_name) THEN
            EXECUTE format('CREATE ROLE %I NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS', role_name);
        ELSIF EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = role_name AND
            (rolcanlogin OR rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls)) THEN
            RAISE EXCEPTION '权限组属性不安全，拒绝继续';
        END IF;
        IF EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m JOIN pg_catalog.pg_roles r ON r.oid = m.member WHERE r.rolname = role_name) THEN
            RAISE EXCEPTION '权限组继承其他角色，拒绝继续';
        END IF;
    END LOOP;
END $$;

-- 数据库或 public schema 的所有者拥有不可通过普通 REVOKE 去除的权限，运行组不得占有它们。
DO $$ BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_catalog.pg_roles r
        WHERE r.rolname IN ('liyuanci_api', 'liyuanci_worker', 'liyuanci_identity_maintenance', 'liyuanci_admin_api', 'liyuanci_admin_maintenance', 'liyuanci_domain_worker', 'liyuanci_privacy_maintenance', 'liyuanci_evidence_reader', 'liyuanci_evidence_writer', 'liyuanci_evidence_purger', 'liyuanci_crisis_api', 'liyuanci_evidence_delete_api')
        AND (r.oid = (SELECT datdba FROM pg_catalog.pg_database WHERE datname = current_database())
             OR r.oid = (SELECT nspowner FROM pg_catalog.pg_namespace WHERE nspname = 'public'))
    ) THEN
        RAISE EXCEPTION '运行权限组不得拥有目标数据库或公共命名空间';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_policy WHERE polrelid='public.deletion_jobs'::regclass AND polname NOT IN ('deletion_account_scope','deletion_evidence_scope')) THEN RAISE EXCEPTION '删除待办存在未受管理策略'; END IF;
    -- 未知策略可能是现场限制或历史放权；拒绝覆盖，不能静默删除或与它合并放宽边界。
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_policy WHERE polrelid = 'public.sessions'::regclass
        AND polname NOT IN ('sessions_student_scope', 'sessions_admin_scope', 'sessions_privacy_scope')) THEN
        RAISE EXCEPTION '会话存在未受管理策略，拒绝覆盖权限配置';
    END IF;
END $$;

-- 专用库显式矩阵；不使用未来所有表的默认宽授权。
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
REVOKE ALL ON SCHEMA public, evidence FROM liyuanci_api, liyuanci_worker, liyuanci_identity_maintenance, liyuanci_admin_api, liyuanci_admin_maintenance, liyuanci_domain_worker, liyuanci_privacy_maintenance, liyuanci_evidence_reader, liyuanci_evidence_writer, liyuanci_evidence_purger, liyuanci_crisis_api, liyuanci_evidence_delete_api;
REVOKE ALL ON SCHEMA evidence FROM PUBLIC;
ALTER SCHEMA evidence OWNER TO liyuanci_migrator;
GRANT USAGE, CREATE ON SCHEMA public TO liyuanci_migrator;
-- 迁移凭据可建立后续受控 schema，运行组不获得此数据库级权限。
DO $$ BEGIN
    EXECUTE format('GRANT CREATE ON DATABASE %I TO liyuanci_migrator', current_database());
    EXECUTE format('REVOKE CREATE ON DATABASE %I FROM PUBLIC, liyuanci_api, liyuanci_worker, liyuanci_identity_maintenance, liyuanci_admin_api, liyuanci_admin_maintenance, liyuanci_domain_worker, liyuanci_privacy_maintenance, liyuanci_evidence_reader, liyuanci_evidence_writer, liyuanci_evidence_purger, liyuanci_crisis_api, liyuanci_evidence_delete_api', current_database());
END $$;
GRANT USAGE ON SCHEMA public TO liyuanci_api, liyuanci_worker, liyuanci_identity_maintenance, liyuanci_admin_api, liyuanci_admin_maintenance, liyuanci_domain_worker, liyuanci_privacy_maintenance;
GRANT USAGE ON SCHEMA evidence TO liyuanci_evidence_reader, liyuanci_evidence_writer, liyuanci_evidence_purger;
ALTER TABLE public.schema_migrations OWNER TO liyuanci_migrator;
ALTER TABLE public.accounts OWNER TO liyuanci_migrator;
ALTER TABLE public.identity_lookup_keys OWNER TO liyuanci_migrator;
ALTER TABLE public.identity_secrets OWNER TO liyuanci_migrator;
ALTER TABLE public.identity_lookup_claims OWNER TO liyuanci_migrator;
ALTER TABLE public.identity_names OWNER TO liyuanci_migrator;
ALTER TABLE public.admin_accounts OWNER TO liyuanci_migrator;
ALTER TABLE public.admin_role_bindings OWNER TO liyuanci_migrator;
ALTER TABLE public.sessions OWNER TO liyuanci_migrator;
ALTER TABLE public.assets OWNER TO liyuanci_migrator;
ALTER TABLE public.identity_reviews OWNER TO liyuanci_migrator;
ALTER TABLE public.blocks OWNER TO liyuanci_migrator;
ALTER TABLE public.penalties OWNER TO liyuanci_migrator;
ALTER TABLE public.appeals OWNER TO liyuanci_migrator;
ALTER TABLE public.wishes OWNER TO liyuanci_migrator;
ALTER TABLE public.wish_versions OWNER TO liyuanci_migrator;
ALTER TABLE public.applications OWNER TO liyuanci_migrator;
ALTER TABLE public.matches OWNER TO liyuanci_migrator;
ALTER TABLE public.conversations OWNER TO liyuanci_migrator;
ALTER TABLE public.messages OWNER TO liyuanci_migrator;
ALTER TABLE public.story_versions OWNER TO liyuanci_migrator;
ALTER TABLE public.story_views OWNER TO liyuanci_migrator;
ALTER TABLE public.wish_detail_views OWNER TO liyuanci_migrator;
ALTER TABLE public.wish_supports OWNER TO liyuanci_migrator;
ALTER TABLE public.content_registry OWNER TO liyuanci_migrator;
ALTER TABLE public.wordlist_versions OWNER TO liyuanci_migrator;
ALTER TABLE public.wordlist_entries OWNER TO liyuanci_migrator;
ALTER TABLE public.moderation_tasks OWNER TO liyuanci_migrator;
ALTER TABLE public.reports OWNER TO liyuanci_migrator;
ALTER TABLE public.content_restrictions OWNER TO liyuanci_migrator;
ALTER TABLE public.privacy_holds OWNER TO liyuanci_migrator;
ALTER TABLE public.work_items OWNER TO liyuanci_migrator;
ALTER TABLE public.outbox_events OWNER TO liyuanci_migrator;
ALTER TABLE public.consumer_receipts OWNER TO liyuanci_migrator;
ALTER TABLE public.notifications OWNER TO liyuanci_migrator;
ALTER TABLE public.delivery_attempts OWNER TO liyuanci_migrator;
ALTER TABLE public.command_receipts OWNER TO liyuanci_migrator;
ALTER TABLE public.access_audits OWNER TO liyuanci_migrator;
ALTER TABLE public.deletion_jobs OWNER TO liyuanci_migrator;
ALTER TABLE evidence.evidence_cases OWNER TO liyuanci_migrator;
ALTER TABLE evidence.crisis_cases OWNER TO liyuanci_migrator;
ALTER TABLE evidence.assets OWNER TO liyuanci_migrator;
ALTER TABLE evidence.evidence_items OWNER TO liyuanci_migrator;
ALTER TABLE evidence.evidence_actions OWNER TO liyuanci_migrator;
REVOKE ALL ON public.schema_migrations, public.accounts, public.identity_lookup_keys, public.identity_secrets, public.identity_lookup_claims, public.identity_names, public.admin_accounts, public.admin_role_bindings, public.sessions, public.assets, public.identity_reviews, public.blocks, public.penalties, public.appeals, public.wishes, public.wish_versions, public.applications, public.matches, public.conversations, public.messages, public.story_versions, public.story_views, public.wish_detail_views, public.wish_supports, public.content_registry, public.wordlist_versions, public.wordlist_entries, public.moderation_tasks, public.reports, public.content_restrictions, public.privacy_holds, public.work_items, public.outbox_events, public.consumer_receipts, public.notifications, public.delivery_attempts, public.command_receipts, public.access_audits, public.deletion_jobs, evidence.evidence_cases, evidence.crisis_cases, evidence.assets, evidence.evidence_items, evidence.evidence_actions FROM PUBLIC, liyuanci_api, liyuanci_worker, liyuanci_identity_maintenance, liyuanci_admin_api, liyuanci_admin_maintenance, liyuanci_domain_worker, liyuanci_privacy_maintenance, liyuanci_evidence_reader, liyuanci_evidence_writer, liyuanci_evidence_purger, liyuanci_crisis_api, liyuanci_evidence_delete_api;
-- 表级 REVOKE 不清除历史列级 ACL；显式清理回执列，防止重放后仍可改主体或幂等键。
REVOKE ALL (actor_kind, actor_id, command_kind, key_hash, request_hash, result_ref, expires_at, lifecycle_bound)
ON public.command_receipts FROM PUBLIC, liyuanci_api, liyuanci_worker, liyuanci_identity_maintenance, liyuanci_admin_api, liyuanci_admin_maintenance, liyuanci_domain_worker, liyuanci_privacy_maintenance, liyuanci_evidence_reader, liyuanci_evidence_writer, liyuanci_evidence_purger, liyuanci_crisis_api, liyuanci_evidence_delete_api;
GRANT SELECT, INSERT ON public.story_views, public.wish_detail_views TO liyuanci_api;
GRANT SELECT, INSERT, DELETE ON public.wish_supports TO liyuanci_api;
GRANT USAGE ON SEQUENCE public.wish_detail_views_id_seq TO liyuanci_api;
GRANT SELECT, INSERT, UPDATE ON public.accounts, public.sessions, public.identity_names, public.wishes, public.wish_versions, public.applications, public.matches, public.conversations, public.messages, public.story_versions, public.content_registry, public.blocks, public.reports, public.appeals, public.notifications, public.deletion_jobs TO liyuanci_api;
GRANT SELECT ON public.identity_lookup_keys, public.wordlist_versions, public.wordlist_entries, public.penalties, public.identity_reviews, public.content_restrictions, public.privacy_holds, public.assets TO liyuanci_api;
GRANT SELECT, INSERT ON public.identity_secrets, public.identity_lookup_claims, public.identity_reviews, public.assets, public.moderation_tasks, public.work_items, public.outbox_events, public.command_receipts TO liyuanci_api;
GRANT SELECT ON public.accounts TO liyuanci_worker;
GRANT SELECT ON public.accounts TO liyuanci_identity_maintenance;
GRANT SELECT, INSERT, UPDATE, DELETE ON public.identity_lookup_keys, public.identity_secrets, public.identity_lookup_claims, public.identity_names TO liyuanci_identity_maintenance;
GRANT SELECT ON public.admin_accounts, public.admin_role_bindings, public.accounts, public.identity_names, public.identity_secrets, public.identity_reviews, public.assets, public.content_registry, public.wish_versions, public.applications, public.messages, public.story_versions, public.reports, public.appeals, public.penalties TO liyuanci_admin_api;
GRANT SELECT, INSERT, UPDATE ON public.sessions, public.moderation_tasks, public.wordlist_versions, public.wordlist_entries, public.penalties, public.reports, public.appeals, public.content_restrictions, public.access_audits, public.work_items, public.outbox_events TO liyuanci_admin_api;
GRANT SELECT, INSERT ON public.command_receipts TO liyuanci_admin_api;
GRANT UPDATE ON public.identity_reviews, public.accounts TO liyuanci_admin_api;
GRANT SELECT, INSERT, UPDATE, DELETE ON public.admin_accounts, public.admin_role_bindings TO liyuanci_admin_maintenance;
GRANT SELECT, UPDATE ON public.sessions TO liyuanci_admin_maintenance;
GRANT SELECT ON public.accounts, public.wishes, public.wish_versions, public.applications, public.matches, public.conversations, public.messages, public.story_versions, public.content_registry, public.wordlist_versions, public.wordlist_entries, public.content_restrictions, public.privacy_holds TO liyuanci_domain_worker;
GRANT SELECT, INSERT, UPDATE ON public.work_items, public.outbox_events, public.moderation_tasks, public.notifications, public.delivery_attempts, public.consumer_receipts TO liyuanci_domain_worker;
GRANT UPDATE ON public.wishes, public.wish_versions, public.applications, public.matches, public.conversations, public.messages, public.story_versions, public.content_registry TO liyuanci_domain_worker;
GRANT SELECT, UPDATE, DELETE ON public.accounts, public.identity_secrets, public.identity_lookup_claims, public.identity_names, public.sessions, public.assets, public.identity_reviews, public.blocks, public.penalties, public.appeals, public.wishes, public.wish_versions, public.applications, public.matches, public.conversations, public.messages, public.story_versions, public.content_registry, public.moderation_tasks, public.reports, public.content_restrictions, public.privacy_holds, public.work_items, public.outbox_events, public.consumer_receipts, public.notifications, public.delivery_attempts, public.command_receipts, public.access_audits, public.deletion_jobs TO liyuanci_privacy_maintenance;
GRANT INSERT ON public.privacy_holds, public.work_items, public.outbox_events TO liyuanci_privacy_maintenance;
GRANT SELECT ON evidence.evidence_cases, evidence.crisis_cases, evidence.assets, evidence.evidence_items, evidence.evidence_actions TO liyuanci_evidence_reader;
GRANT SELECT, INSERT, UPDATE ON evidence.evidence_cases, evidence.crisis_cases, evidence.assets, evidence.evidence_items TO liyuanci_evidence_writer;
GRANT SELECT, INSERT ON evidence.evidence_actions TO liyuanci_evidence_writer;
GRANT SELECT, UPDATE, DELETE ON evidence.evidence_cases, evidence.crisis_cases, evidence.assets, evidence.evidence_items, evidence.evidence_actions TO liyuanci_evidence_purger;

-- 命名空间隔离在数据库内生效；同一命名空间中的本人/案件授权仍由服务复核。
ALTER TABLE public.sessions ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS sessions_student_scope ON public.sessions;
CREATE POLICY sessions_student_scope ON public.sessions FOR ALL TO liyuanci_api, liyuanci_identity_maintenance
    USING (account_id IS NOT NULL) WITH CHECK (account_id IS NOT NULL);
DROP POLICY IF EXISTS sessions_admin_scope ON public.sessions;
CREATE POLICY sessions_admin_scope ON public.sessions FOR ALL TO liyuanci_admin_api, liyuanci_admin_maintenance, liyuanci_crisis_api, liyuanci_evidence_delete_api
    USING (admin_id IS NOT NULL) WITH CHECK (admin_id IS NOT NULL);
DROP POLICY IF EXISTS sessions_privacy_scope ON public.sessions;
CREATE POLICY sessions_privacy_scope ON public.sessions FOR ALL TO liyuanci_privacy_maintenance
    USING (account_id IS NOT NULL) WITH CHECK (account_id IS NOT NULL);

-- 命令入口在同一主体锁内重用过期回执，不删除未过期结果，更新权限仅限回执字段。
GRANT UPDATE (request_hash, result_ref, expires_at) ON public.command_receipts TO liyuanci_api, liyuanci_admin_api;
GRANT UPDATE (lifecycle_bound) ON public.command_receipts TO liyuanci_api;

-- 后台 API 需要锁定当前授权主体，但不应获得修改后台身份表的权限。
CREATE OR REPLACE FUNCTION public.lock_command_admin(subject uuid)
RETURNS TABLE(id uuid, status text, auth_epoch bigint)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = pg_catalog
AS $$ SELECT a.id, a.status, a.auth_epoch FROM public.admin_accounts a WHERE a.id = subject FOR UPDATE $$;
ALTER FUNCTION public.lock_command_admin(uuid) OWNER TO liyuanci_migrator;
COMMENT ON FUNCTION public.lock_command_admin(uuid) IS '仅锁定并返回后台授权 guard，锁随调用事务结束，不提供身份修改能力';
REVOKE ALL ON FUNCTION public.lock_command_admin(uuid) FROM PUBLIC, liyuanci_api, liyuanci_worker, liyuanci_identity_maintenance, liyuanci_admin_api, liyuanci_admin_maintenance, liyuanci_domain_worker, liyuanci_privacy_maintenance, liyuanci_evidence_reader, liyuanci_evidence_writer, liyuanci_evidence_purger, liyuanci_crisis_api, liyuanci_evidence_delete_api;
GRANT EXECUTE ON FUNCTION public.lock_command_admin(uuid) TO liyuanci_admin_api, liyuanci_admin_maintenance;

-- 领域消费者需要串行复核账号资格，但不能因此获得修改账号的宽权限。
CREATE OR REPLACE FUNCTION public.lock_command_account(subject uuid)
RETURNS TABLE(id uuid, lifecycle text, verification text, auth_epoch bigint, version bigint)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = pg_catalog
AS $$ SELECT a.id, a.lifecycle, a.verification, a.auth_epoch, a.version FROM public.accounts a WHERE a.id = subject FOR UPDATE $$;
ALTER FUNCTION public.lock_command_account(uuid) OWNER TO liyuanci_migrator;
COMMENT ON FUNCTION public.lock_command_account(uuid) IS '锁定账号 guard 并返回当前授权元数据，不提供账号修改能力';
REVOKE ALL ON FUNCTION public.lock_command_account(uuid) FROM PUBLIC, liyuanci_api, liyuanci_worker, liyuanci_identity_maintenance, liyuanci_admin_api, liyuanci_admin_maintenance, liyuanci_domain_worker, liyuanci_privacy_maintenance, liyuanci_evidence_reader, liyuanci_evidence_writer, liyuanci_evidence_purger, liyuanci_crisis_api, liyuanci_evidence_delete_api;
GRANT EXECUTE ON FUNCTION public.lock_command_account(uuid) TO liyuanci_api, liyuanci_admin_api, liyuanci_domain_worker, liyuanci_privacy_maintenance;

-- 用户目录只需辨别已持有令牌的会话域，不授予后台读取学生会话的RLS权限。
ALTER FUNCTION public.is_live_student_session(bytea) OWNER TO liyuanci_migrator;
REVOKE ALL ON FUNCTION public.is_live_student_session(bytea) FROM PUBLIC, liyuanci_api, liyuanci_worker, liyuanci_identity_maintenance, liyuanci_admin_api, liyuanci_admin_maintenance, liyuanci_domain_worker, liyuanci_privacy_maintenance, liyuanci_evidence_reader, liyuanci_evidence_writer, liyuanci_evidence_purger, liyuanci_crisis_api, liyuanci_evidence_delete_api;
GRANT EXECUTE ON FUNCTION public.is_live_student_session(bytea) TO liyuanci_admin_api;

-- 后台重驱动仅检查/追加去重标识，不能改写既有回执或读取无关完成时间。
REVOKE ALL (consumer_kind, operation_id, completed_at) ON public.consumer_receipts FROM PUBLIC, liyuanci_admin_api;
GRANT SELECT (consumer_kind, operation_id), INSERT (consumer_kind, operation_id) ON public.consumer_receipts TO liyuanci_admin_api;

-- 独立后台身份连接只复用维护组；业务后台API不因此获得口令或身份写入权限。
ALTER TABLE public.admin_account_actions OWNER TO liyuanci_migrator;
REVOKE ALL ON public.admin_account_actions FROM PUBLIC, liyuanci_api, liyuanci_worker, liyuanci_identity_maintenance, liyuanci_admin_api, liyuanci_admin_maintenance, liyuanci_domain_worker, liyuanci_privacy_maintenance, liyuanci_evidence_reader, liyuanci_evidence_writer, liyuanci_evidence_purger, liyuanci_crisis_api, liyuanci_evidence_delete_api;
GRANT SELECT, INSERT ON public.admin_account_actions TO liyuanci_admin_maintenance;
GRANT INSERT ON public.sessions TO liyuanci_admin_maintenance;
GRANT SELECT, INSERT ON public.command_receipts TO liyuanci_admin_maintenance;
GRANT UPDATE (request_hash, result_ref, expires_at) ON public.command_receipts TO liyuanci_admin_maintenance;

-- 学生身份装配使用专用身份维护组，不向普通API或后台身份池开放微信占用/会话写入。
ALTER TABLE public.student_login_exchanges OWNER TO liyuanci_migrator;
REVOKE ALL ON public.student_login_exchanges FROM PUBLIC, liyuanci_api, liyuanci_worker, liyuanci_identity_maintenance, liyuanci_admin_api, liyuanci_admin_maintenance, liyuanci_domain_worker, liyuanci_privacy_maintenance, liyuanci_evidence_reader, liyuanci_evidence_writer, liyuanci_evidence_purger, liyuanci_crisis_api, liyuanci_evidence_delete_api;
GRANT SELECT, INSERT, UPDATE ON public.student_login_exchanges TO liyuanci_identity_maintenance;
GRANT SELECT, INSERT ON public.sessions TO liyuanci_identity_maintenance;
GRANT UPDATE (revoked_at) ON public.sessions TO liyuanci_identity_maintenance;
GRANT INSERT ON public.accounts TO liyuanci_identity_maintenance;
GRANT UPDATE (nickname, hide_identity_tags, version, mbti) ON public.accounts TO liyuanci_identity_maintenance;
GRANT SELECT, INSERT ON public.command_receipts TO liyuanci_identity_maintenance;
GRANT UPDATE (request_hash, result_ref, expires_at) ON public.command_receipts TO liyuanci_identity_maintenance;
GRANT EXECUTE ON FUNCTION public.lock_command_account(uuid) TO liyuanci_identity_maintenance;
GRANT SELECT ON public.penalties TO liyuanci_identity_maintenance;

-- 学生卡暂存与外部处理分配给独立领域身份；普通后台列表不能读取图片密文。
ALTER TABLE public.student_card_payloads OWNER TO liyuanci_migrator;
REVOKE ALL ON public.student_card_payloads FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger, liyuanci_crisis_api, liyuanci_evidence_delete_api;
GRANT SELECT,INSERT ON public.assets,public.student_card_payloads TO liyuanci_identity_maintenance;
GRANT SELECT,INSERT ON public.work_items,public.outbox_events TO liyuanci_identity_maintenance;
GRANT SELECT,UPDATE ON public.assets TO liyuanci_domain_worker;
GRANT SELECT,DELETE ON public.student_card_payloads TO liyuanci_domain_worker;
GRANT SELECT,DELETE ON public.student_card_payloads TO liyuanci_privacy_maintenance;

-- 人工认证按用途隔离数据库池；审核通过时只授予必要的加密身份绑定权限。
GRANT SELECT, INSERT, UPDATE ON public.identity_reviews TO liyuanci_identity_maintenance;
GRANT UPDATE (verification) ON public.accounts TO liyuanci_identity_maintenance;
GRANT SELECT ON public.identity_lookup_keys, public.identity_lookup_claims TO liyuanci_admin_api;
GRANT INSERT ON public.identity_lookup_claims, public.identity_secrets, public.identity_names TO liyuanci_admin_api;
-- PostgreSQL行锁要求至少一列UPDATE权限；只授予版本列，不允许审核入口改写对象键或扫描结果。
GRANT UPDATE (version) ON public.assets TO liyuanci_identity_maintenance, liyuanci_admin_api;
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = 'public' AND table_name = 'assets' AND column_name = 'student_card_slot'
    ) THEN
        GRANT UPDATE (student_card_slot) ON public.assets TO liyuanci_identity_maintenance;
    END IF;
    IF EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = 'public' AND table_name = 'assets' AND column_name = 'student_card_cleanup_at'
    ) THEN
        GRANT UPDATE (student_card_cleanup_at) ON public.assets TO liyuanci_identity_maintenance;
        GRANT SELECT (asset_id) ON public.identity_reviews TO liyuanci_domain_worker;
    END IF;
END
$$;

-- 心愿命令只使旧审核/工作失效，不允许学生接口写入人工结论或删除历史审核记录。
GRANT UPDATE (status,version) ON public.moderation_tasks TO liyuanci_api;
GRANT UPDATE (status, lease_until, version) ON public.work_items TO liyuanci_api;

-- 词库与扫描快照采用独立窄权限；普通API不读取待放行脱敏候选。
ALTER TABLE public.wordlist_heads OWNER TO liyuanci_migrator;
ALTER TABLE public.moderation_scans OWNER TO liyuanci_migrator;
REVOKE ALL ON public.wordlist_heads,public.moderation_scans FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger, liyuanci_crisis_api, liyuanci_evidence_delete_api;
GRANT SELECT,UPDATE ON public.wordlist_heads TO liyuanci_admin_api;
GRANT SELECT ON public.wordlist_heads TO liyuanci_domain_worker,liyuanci_api;
GRANT SELECT ON public.moderation_scans TO liyuanci_admin_api;
GRANT SELECT,INSERT ON public.moderation_scans TO liyuanci_domain_worker;
GRANT SELECT,DELETE ON public.moderation_scans TO liyuanci_privacy_maintenance;
GRANT INSERT ON public.content_restrictions TO liyuanci_domain_worker;
GRANT SELECT ON public.wishes,public.privacy_holds TO liyuanci_admin_api;
GRANT UPDATE (state,version) ON public.wishes TO liyuanci_admin_api;
GRANT UPDATE (moderation_status,public_body,identity_tags,school_related,school_detection_version,school_detection_state,wordlist_version) ON public.wish_versions TO liyuanci_admin_api;
GRANT UPDATE (status,school_related,school_detection_version,school_detection_state) ON public.content_registry TO liyuanci_admin_api;

-- 草案和归档内容不提供编辑能力，状态转换只允许资源版本及生命周期列。
REVOKE UPDATE,DELETE ON public.wordlist_entries FROM liyuanci_admin_api;
REVOKE UPDATE ON public.wordlist_versions FROM liyuanci_admin_api;
GRANT UPDATE (status,version) ON public.wordlist_versions TO liyuanci_admin_api;

-- 最终扫描复核读取当前处罚元数据，领域工作组仍没有处罚写入权。
GRANT SELECT ON public.penalties TO liyuanci_domain_worker;

-- 应愿审核与匹配复核只读双向拉黑，不授予领域消费者操作黑名单的权限。
GRANT SELECT ON public.blocks TO liyuanci_domain_worker,liyuanci_admin_api;
GRANT UPDATE (status,version,public_message_cipher) ON public.applications TO liyuanci_admin_api;
GRANT SELECT,INSERT ON public.notifications TO liyuanci_admin_api;
GRANT SELECT ON public.matches TO liyuanci_admin_api;

-- 私聊终审沿用统一锁序，只授予送达所需字段写权限。
GRANT SELECT ON public.conversations TO liyuanci_admin_api;
GRANT UPDATE (next_delivery_seq,version) ON public.conversations TO liyuanci_admin_api;
GRANT UPDATE (status,version,delivery_seq,delivered_at) ON public.messages TO liyuanci_admin_api;
GRANT UPDATE (version) ON public.matches TO liyuanci_admin_api;

-- 分享只持有技术引用，不授予运行身份DDL或历史正文快照能力。
ALTER TABLE public.share_links OWNER TO liyuanci_migrator;
REVOKE ALL ON public.share_links FROM PUBLIC,liyuanci_api,liyuanci_domain_worker,liyuanci_admin_api,liyuanci_privacy_maintenance;
GRANT SELECT,INSERT ON public.share_links TO liyuanci_api;
GRANT SELECT,DELETE ON public.share_links TO liyuanci_privacy_maintenance;
GRANT UPDATE (current_story_version) ON public.wishes TO liyuanci_admin_api;
GRANT UPDATE (moderation_status,public_body,identity_tags,school_related,school_detection_version,school_detection_state,wordlist_version,published_at) ON public.story_versions TO liyuanci_admin_api;
GRANT UPDATE (status,released_at) ON public.privacy_holds TO liyuanci_admin_api,liyuanci_domain_worker;

-- 安全治理仍区分学生可确认警告列和后台可写处罚列，不开放DDL或任意处罚写权限。
ALTER TABLE public.report_types OWNER TO liyuanci_migrator;
REVOKE ALL ON public.report_types FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance;
GRANT SELECT ON public.report_types TO liyuanci_api,liyuanci_admin_api;
GRANT DELETE ON public.blocks TO liyuanci_api;
GRANT UPDATE (first_displayed_at,confirmable_at,acknowledged_at,version) ON public.penalties TO liyuanci_api;
GRANT UPDATE (restriction_epoch) ON public.wishes TO liyuanci_admin_api;
GRANT UPDATE (write_epoch) ON public.conversations TO liyuanci_admin_api;
GRANT UPDATE (cancel_reason) ON public.applications TO liyuanci_admin_api;

-- 内容危机命中必须在原领域事务内保存限定证据；只授指定证据表，不授DDL或清除权限。
GRANT USAGE ON SCHEMA evidence TO liyuanci_crisis_api,liyuanci_domain_worker;
GRANT SELECT,INSERT ON evidence.evidence_cases,evidence.evidence_items,evidence.evidence_actions TO liyuanci_crisis_api,liyuanci_domain_worker;
GRANT SELECT,INSERT,UPDATE ON evidence.crisis_cases,evidence.crisis_deliveries TO liyuanci_crisis_api,liyuanci_domain_worker;
GRANT SELECT ON public.identity_secrets TO liyuanci_domain_worker;
ALTER TABLE evidence.crisis_deliveries OWNER TO liyuanci_migrator;
ALTER TABLE public.care_cards OWNER TO liyuanci_migrator;
REVOKE ALL ON evidence.crisis_deliveries,public.care_cards FROM PUBLIC;
GRANT SELECT,INSERT ON public.care_cards TO liyuanci_domain_worker;
GRANT SELECT ON public.care_cards TO liyuanci_api;
GRANT SELECT,UPDATE,DELETE ON public.care_cards TO liyuanci_privacy_maintenance;
GRANT SELECT ON evidence.crisis_deliveries TO liyuanci_evidence_reader;
GRANT SELECT,INSERT,UPDATE ON evidence.crisis_deliveries TO liyuanci_evidence_writer;
GRANT SELECT,UPDATE,DELETE ON evidence.crisis_deliveries TO liyuanci_evidence_purger;

-- 危机运行组使用显式最小后台权限，不继承普通审核组，不写身份、词库、处罚或证据删除。
GRANT USAGE ON SCHEMA public TO liyuanci_crisis_api;
GRANT SELECT ON public.admin_accounts,public.admin_role_bindings,public.accounts,public.identity_secrets,public.sessions,public.wishes,public.wish_versions,public.story_versions,public.applications,public.messages,public.matches,public.conversations,public.moderation_tasks,public.moderation_scans,public.content_registry,public.reports,public.penalties,public.blocks,public.privacy_holds TO liyuanci_crisis_api;
GRANT UPDATE (id) ON public.sessions TO liyuanci_crisis_api;
GRANT EXECUTE ON FUNCTION public.lock_command_admin(uuid),public.lock_command_account(uuid) TO liyuanci_crisis_api;
GRANT SELECT,INSERT ON public.command_receipts TO liyuanci_crisis_api;
GRANT UPDATE (request_hash,result_ref,expires_at) ON public.command_receipts TO liyuanci_crisis_api;
GRANT INSERT,UPDATE ON public.moderation_tasks TO liyuanci_crisis_api;
GRANT INSERT ON public.moderation_scans TO liyuanci_crisis_api;
GRANT SELECT,INSERT,UPDATE ON public.content_restrictions TO liyuanci_crisis_api;
GRANT UPDATE (state,version,restriction_epoch) ON public.wishes TO liyuanci_crisis_api;
GRANT UPDATE (review_task_id,moderation_status,public_body) ON public.wish_versions,public.story_versions TO liyuanci_crisis_api;
GRANT UPDATE (review_task_id,status,version,public_message_cipher) ON public.applications TO liyuanci_crisis_api;
GRANT UPDATE (review_task_id,status,version) ON public.messages TO liyuanci_crisis_api;
GRANT UPDATE (version) ON public.conversations,public.matches TO liyuanci_crisis_api;
GRANT UPDATE (status) ON public.content_registry TO liyuanci_crisis_api;
GRANT UPDATE (status,handler_id,version) ON public.reports TO liyuanci_crisis_api;

-- 隐私受理与清理使用独立运行组，不授普通API物理删除或证据清除权。
GRANT INSERT ON public.deletion_jobs TO liyuanci_privacy_maintenance;
GRANT SELECT,DELETE ON public.share_links,public.student_login_exchanges TO liyuanci_privacy_maintenance;
GRANT SELECT,INSERT ON public.command_receipts TO liyuanci_privacy_maintenance;
GRANT UPDATE (request_hash,result_ref,expires_at) ON public.command_receipts TO liyuanci_privacy_maintenance;
GRANT USAGE ON SCHEMA public,evidence TO liyuanci_evidence_delete_api;
GRANT SELECT ON public.admin_accounts,public.admin_role_bindings,public.sessions TO liyuanci_evidence_delete_api;
GRANT UPDATE (revoked_at) ON public.sessions TO liyuanci_evidence_delete_api;
GRANT SELECT,INSERT ON public.command_receipts TO liyuanci_evidence_delete_api;
GRANT UPDATE (request_hash,result_ref,expires_at) ON public.command_receipts TO liyuanci_evidence_delete_api;
GRANT SELECT,INSERT,UPDATE ON public.deletion_jobs TO liyuanci_evidence_delete_api;
GRANT SELECT,UPDATE ON evidence.evidence_cases,evidence.crisis_cases,evidence.crisis_deliveries TO liyuanci_evidence_delete_api;
GRANT SELECT ON evidence.evidence_items TO liyuanci_evidence_delete_api;
GRANT INSERT ON evidence.evidence_actions TO liyuanci_evidence_delete_api;
GRANT EXECUTE ON FUNCTION public.lock_command_admin(uuid) TO liyuanci_evidence_delete_api;
GRANT USAGE ON SCHEMA public TO liyuanci_evidence_purger;
GRANT SELECT,INSERT,UPDATE ON public.deletion_jobs TO liyuanci_evidence_purger;

GRANT INSERT ON public.wish_versions,public.story_versions,public.content_registry TO liyuanci_privacy_maintenance;

-- 删除待办按范围隔离，普通运行身份不能枚举匿名回执或读另一范围技术引用。
REVOKE ALL ON public.deletion_jobs FROM liyuanci_api;
ALTER TABLE public.deletion_jobs ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS deletion_account_scope ON public.deletion_jobs;
CREATE POLICY deletion_account_scope ON public.deletion_jobs FOR ALL TO liyuanci_privacy_maintenance USING (scope='account') WITH CHECK (scope='account');
DROP POLICY IF EXISTS deletion_evidence_scope ON public.deletion_jobs;
CREATE POLICY deletion_evidence_scope ON public.deletion_jobs FOR ALL TO liyuanci_evidence_delete_api,liyuanci_evidence_purger USING (scope='evidence') WITH CHECK (scope='evidence');

GRANT SELECT (id) ON evidence.evidence_actions TO liyuanci_evidence_delete_api;

-- 树洞按用途显式授权；普通后台没有原文、候选或匿名映射的整表读取能力。
ALTER TABLE public.whisper_preferences OWNER TO liyuanci_migrator;
REVOKE ALL ON public.whisper_preferences FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
REVOKE ALL (account_id,version,active_nickname_version,candidate_nickname_version,next_nickname_version) ON public.whisper_preferences FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
GRANT SELECT,INSERT ON public.whisper_preferences TO liyuanci_api;
GRANT SELECT ON public.whisper_preferences TO liyuanci_domain_worker;
GRANT SELECT,DELETE ON public.whisper_preferences TO liyuanci_privacy_maintenance;
GRANT UPDATE (version,candidate_nickname_version,next_nickname_version) ON public.whisper_preferences TO liyuanci_api;
GRANT SELECT (account_id,version,active_nickname_version,candidate_nickname_version,next_nickname_version) ON public.whisper_preferences TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (version) ON public.whisper_preferences TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (version,active_nickname_version,candidate_nickname_version) ON public.whisper_preferences TO liyuanci_domain_worker;
GRANT UPDATE (version) ON public.whisper_preferences TO liyuanci_privacy_maintenance;
ALTER TABLE public.whisper_nickname_versions OWNER TO liyuanci_migrator;
REVOKE ALL ON public.whisper_nickname_versions FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
REVOKE ALL (account_id,nickname_version,content_registry_id,label_cipher,public_label,review_state,control_version,review_round,review_task_id,revoked_at,created_at) ON public.whisper_nickname_versions FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
GRANT SELECT,INSERT ON public.whisper_nickname_versions TO liyuanci_api;
GRANT SELECT ON public.whisper_nickname_versions TO liyuanci_domain_worker;
GRANT SELECT,DELETE ON public.whisper_nickname_versions TO liyuanci_privacy_maintenance;
GRANT UPDATE (review_state,review_round,review_task_id) ON public.whisper_nickname_versions TO liyuanci_api;
GRANT SELECT (account_id,nickname_version,content_registry_id,review_state,control_version,review_round,review_task_id,revoked_at,created_at) ON public.whisper_nickname_versions TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (control_version) ON public.whisper_nickname_versions TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (public_label,review_state,control_version,review_round,review_task_id,revoked_at) ON public.whisper_nickname_versions TO liyuanci_domain_worker;
GRANT UPDATE (label_cipher,public_label,review_state,control_version,review_task_id) ON public.whisper_nickname_versions TO liyuanci_privacy_maintenance;
ALTER TABLE public.whisper_posts OWNER TO liyuanci_migrator;
REVOKE ALL ON public.whisper_posts FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
REVOKE ALL (id,owner_id,version,current_content_version,published_content_version,lifecycle,review_state,publish_intent,comments_open,comments_epoch,privacy_epoch,restriction_epoch,review_round,created_at,updated_at,published_at) ON public.whisper_posts FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
GRANT SELECT,INSERT ON public.whisper_posts TO liyuanci_api;
GRANT SELECT ON public.whisper_posts TO liyuanci_domain_worker;
GRANT SELECT,DELETE ON public.whisper_posts TO liyuanci_privacy_maintenance;
GRANT UPDATE (version,current_content_version,published_content_version,lifecycle,review_state,publish_intent,comments_open,comments_epoch,privacy_epoch,restriction_epoch,review_round,updated_at,published_at) ON public.whisper_posts TO liyuanci_api;
GRANT SELECT (id,owner_id,version,current_content_version,published_content_version,lifecycle,review_state,publish_intent,comments_open,comments_epoch,privacy_epoch,restriction_epoch,review_round,created_at,updated_at,published_at) ON public.whisper_posts TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (version) ON public.whisper_posts TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (version,published_content_version,review_state,comments_epoch,privacy_epoch,restriction_epoch,review_round,updated_at,published_at) ON public.whisper_posts TO liyuanci_domain_worker;
GRANT UPDATE (version,published_content_version,lifecycle,review_state,publish_intent,comments_epoch,privacy_epoch,restriction_epoch) ON public.whisper_posts TO liyuanci_privacy_maintenance;
ALTER TABLE public.whisper_post_versions OWNER TO liyuanci_migrator;
REVOKE ALL ON public.whisper_post_versions FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
REVOKE ALL (post_id,content_version,content_registry_id,body_cipher,candidate_cipher,identity_mode,identity_cipher,nickname_version,dictionary_version,review_state,review_task_id,public_identity,public_body,school_related,notice_codes,created_at) ON public.whisper_post_versions FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
GRANT SELECT,INSERT ON public.whisper_post_versions TO liyuanci_api;
GRANT SELECT ON public.whisper_post_versions TO liyuanci_domain_worker;
GRANT SELECT,DELETE ON public.whisper_post_versions TO liyuanci_privacy_maintenance;
GRANT UPDATE (review_state,review_task_id,public_body,public_identity) ON public.whisper_post_versions TO liyuanci_api;
GRANT SELECT (post_id,content_version,content_registry_id,identity_mode,nickname_version,dictionary_version,review_state,review_task_id,school_related,created_at) ON public.whisper_post_versions TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (review_state) ON public.whisper_post_versions TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (candidate_cipher,review_state,review_task_id,public_identity,public_body,school_related,notice_codes) ON public.whisper_post_versions TO liyuanci_domain_worker;
GRANT UPDATE (body_cipher,candidate_cipher,identity_cipher,review_state,review_task_id,public_identity,public_body) ON public.whisper_post_versions TO liyuanci_privacy_maintenance;
ALTER TABLE public.whisper_aliases OWNER TO liyuanci_migrator;
REVOKE ALL ON public.whisper_aliases FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
REVOKE ALL (post_id,actor_id,label) ON public.whisper_aliases FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
GRANT SELECT,INSERT ON public.whisper_aliases TO liyuanci_api;
GRANT SELECT ON public.whisper_aliases TO liyuanci_domain_worker;
GRANT SELECT,DELETE ON public.whisper_aliases TO liyuanci_privacy_maintenance;
ALTER TABLE public.whisper_comments OWNER TO liyuanci_migrator;
REVOKE ALL ON public.whisper_comments FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
REVOKE ALL (id,post_id,author_id,version,content_version,parent_content_version,comments_epoch,review_state,lifecycle,privacy_epoch,restriction_epoch,review_round,published_at,created_at,updated_at,recovery_cipher) ON public.whisper_comments FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
GRANT SELECT,INSERT ON public.whisper_comments TO liyuanci_api;
GRANT SELECT ON public.whisper_comments TO liyuanci_domain_worker;
GRANT SELECT,DELETE ON public.whisper_comments TO liyuanci_privacy_maintenance;
GRANT UPDATE (version,post_id,content_version,parent_content_version,comments_epoch,review_state,lifecycle,review_round,updated_at) ON public.whisper_comments TO liyuanci_api;
GRANT SELECT (id,post_id,author_id,version,content_version,parent_content_version,comments_epoch,review_state,lifecycle,privacy_epoch,restriction_epoch,review_round,published_at,created_at,updated_at) ON public.whisper_comments TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (version) ON public.whisper_comments TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (version,comments_epoch,review_state,privacy_epoch,restriction_epoch,review_round,published_at,updated_at,recovery_cipher) ON public.whisper_comments TO liyuanci_domain_worker;
GRANT UPDATE (post_id,version,comments_epoch,review_state,lifecycle,privacy_epoch,restriction_epoch,recovery_cipher) ON public.whisper_comments TO liyuanci_privacy_maintenance;
ALTER TABLE public.whisper_comment_versions OWNER TO liyuanci_migrator;
REVOKE ALL ON public.whisper_comment_versions FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
REVOKE ALL (comment_id,content_version,content_registry_id,body_cipher,candidate_cipher,identity_mode,identity_cipher,nickname_version,dictionary_version,review_state,review_task_id,public_identity,public_body,school_related,notice_codes,review_result_cipher,created_at) ON public.whisper_comment_versions FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
GRANT SELECT,INSERT ON public.whisper_comment_versions TO liyuanci_api;
GRANT SELECT ON public.whisper_comment_versions TO liyuanci_domain_worker;
GRANT SELECT,DELETE ON public.whisper_comment_versions TO liyuanci_privacy_maintenance;
GRANT UPDATE (review_state,review_task_id,public_body,public_identity) ON public.whisper_comment_versions TO liyuanci_api;
GRANT SELECT (comment_id,content_version,content_registry_id,identity_mode,nickname_version,dictionary_version,review_state,review_task_id,school_related,created_at) ON public.whisper_comment_versions TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (review_state) ON public.whisper_comment_versions TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (candidate_cipher,review_state,review_task_id,public_identity,public_body,school_related,notice_codes,review_result_cipher) ON public.whisper_comment_versions TO liyuanci_domain_worker;
GRANT UPDATE (body_cipher,candidate_cipher,identity_cipher,review_state,review_task_id,public_identity,public_body,review_result_cipher) ON public.whisper_comment_versions TO liyuanci_privacy_maintenance;
ALTER TABLE public.whisper_hugs OWNER TO liyuanci_migrator;
REVOKE ALL ON public.whisper_hugs FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
REVOKE ALL (post_id,actor_id,active,version,activated_at) ON public.whisper_hugs FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
GRANT SELECT,INSERT ON public.whisper_hugs TO liyuanci_api;
GRANT SELECT ON public.whisper_hugs TO liyuanci_domain_worker;
GRANT SELECT,DELETE ON public.whisper_hugs TO liyuanci_privacy_maintenance;
GRANT UPDATE (active,version,activated_at) ON public.whisper_hugs TO liyuanci_api;
GRANT UPDATE (version) ON public.whisper_hugs TO liyuanci_domain_worker;
GRANT UPDATE (version) ON public.whisper_hugs TO liyuanci_privacy_maintenance;
ALTER TABLE public.whisper_capsules OWNER TO liyuanci_migrator;
REVOKE ALL ON public.whisper_capsules FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
REVOKE ALL (id,owner_id,version,content_registry_id,body_cipher,unlock_at,review_state,lifecycle,privacy_epoch,restriction_epoch,review_round,review_task_id,created_at) ON public.whisper_capsules FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
GRANT SELECT,INSERT ON public.whisper_capsules TO liyuanci_api;
GRANT SELECT ON public.whisper_capsules TO liyuanci_domain_worker;
GRANT SELECT,DELETE ON public.whisper_capsules TO liyuanci_privacy_maintenance;
GRANT UPDATE (version,body_cipher,lifecycle,review_state,review_round,review_task_id) ON public.whisper_capsules TO liyuanci_api;
GRANT SELECT (id,owner_id,version,content_registry_id,unlock_at,review_state,lifecycle,privacy_epoch,restriction_epoch,review_round,review_task_id,created_at) ON public.whisper_capsules TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (version) ON public.whisper_capsules TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (version,review_state,privacy_epoch,restriction_epoch,review_round,review_task_id) ON public.whisper_capsules TO liyuanci_domain_worker;
GRANT UPDATE (version,body_cipher,review_state,lifecycle,privacy_epoch,restriction_epoch,review_task_id) ON public.whisper_capsules TO liyuanci_privacy_maintenance;
ALTER TABLE public.whisper_notification_refs OWNER TO liyuanci_migrator;
REVOKE ALL ON public.whisper_notification_refs FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
REVOKE ALL (notification_id,kind,source_id,target_kind,target_id,comment_id,suppressed) ON public.whisper_notification_refs FROM PUBLIC,liyuanci_api,liyuanci_worker,liyuanci_identity_maintenance,liyuanci_admin_api,liyuanci_admin_maintenance,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_evidence_reader,liyuanci_evidence_writer,liyuanci_evidence_purger,liyuanci_crisis_api,liyuanci_evidence_delete_api;
GRANT SELECT,INSERT ON public.whisper_notification_refs TO liyuanci_api;
GRANT SELECT ON public.whisper_notification_refs TO liyuanci_domain_worker;
GRANT SELECT,DELETE ON public.whisper_notification_refs TO liyuanci_privacy_maintenance;
GRANT INSERT ON public.whisper_notification_refs TO liyuanci_domain_worker;

ALTER FUNCTION public.read_whisper_review_payload(bytea,uuid) OWNER TO liyuanci_migrator;
REVOKE ALL ON FUNCTION public.read_whisper_review_payload(bytea,uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.read_whisper_review_payload(bytea,uuid) TO liyuanci_admin_api;
GRANT SELECT (public_label) ON public.whisper_nickname_versions TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (version,active_nickname_version,candidate_nickname_version) ON public.whisper_preferences TO liyuanci_admin_api;
GRANT UPDATE (public_label,review_state,control_version,review_round,review_task_id,revoked_at) ON public.whisper_nickname_versions TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (version,published_content_version,review_state,comments_epoch,restriction_epoch,review_round,updated_at,published_at) ON public.whisper_posts TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (candidate_cipher,review_state,review_task_id,public_identity,public_body,school_related,notice_codes) ON public.whisper_post_versions TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (version,review_state,restriction_epoch,review_round,published_at,updated_at) ON public.whisper_comments TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (candidate_cipher,review_state,review_task_id,public_identity,public_body,school_related,notice_codes,review_result_cipher) ON public.whisper_comment_versions TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (version,review_state,restriction_epoch,review_round,review_task_id) ON public.whisper_capsules TO liyuanci_admin_api,liyuanci_crisis_api;
ALTER FUNCTION public.whisper_public_report_body(text,uuid) OWNER TO liyuanci_migrator;
REVOKE ALL ON FUNCTION public.whisper_public_report_body(text,uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.whisper_public_report_body(text,uuid) TO liyuanci_api,liyuanci_admin_api,liyuanci_crisis_api,liyuanci_domain_worker;
GRANT UPDATE (version,active_nickname_version,candidate_nickname_version) ON public.whisper_preferences TO liyuanci_crisis_api;
ALTER FUNCTION public.read_whisper_crisis_payload(bytea,uuid,uuid) OWNER TO liyuanci_migrator;
REVOKE ALL ON FUNCTION public.read_whisper_crisis_payload(bytea,uuid,uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.read_whisper_crisis_payload(bytea,uuid,uuid) TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (lifecycle_bound) ON public.command_receipts TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (version) ON evidence.evidence_cases TO liyuanci_crisis_api;
GRANT SELECT,INSERT ON public.work_items,public.outbox_events TO liyuanci_crisis_api;
GRANT UPDATE (lifecycle_bound) ON public.command_receipts TO liyuanci_evidence_delete_api;
GRANT UPDATE (source_module) ON public.deletion_jobs TO liyuanci_evidence_delete_api;

-- 人工批准暖评与自动批准共用唯一站内事件，普通后台不读取通知正文。
GRANT SELECT,INSERT ON public.whisper_notification_refs TO liyuanci_admin_api;
GRANT UPDATE (published_at) ON public.whisper_comments TO liyuanci_api;

-- 本人胶囊终结清除已经建立的普通通知引用，不触碰独立证据。
GRANT DELETE ON public.whisper_notification_refs,public.notifications,public.delivery_attempts TO liyuanci_api;
GRANT UPDATE (next_at) ON public.work_items TO liyuanci_api;
GRANT UPDATE (next_at,superseded_at,lease_until) ON public.outbox_events TO liyuanci_api;
GRANT SELECT (notification_id) ON public.delivery_attempts TO liyuanci_api;
GRANT UPDATE (reason,revision_suggestion) ON public.moderation_tasks TO liyuanci_api;

ALTER TABLE public.interaction_block_policy OWNER TO liyuanci_migrator;
REVOKE ALL ON public.interaction_block_policy FROM PUBLIC;
-- 学生会话Me投影也读取匿名切换状态；只授全局策略读取，不授修改或树洞私密表读取。
GRANT SELECT ON public.interaction_block_policy TO liyuanci_api,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_identity_maintenance;
GRANT UPDATE (version,updated_at,recovery_cipher,post_id,privacy_epoch) ON public.whisper_comments TO liyuanci_privacy_maintenance;
GRANT UPDATE (body_cipher,candidate_cipher,identity_cipher,public_body,public_identity,review_result_cipher,nickname_version) ON public.whisper_comment_versions TO liyuanci_privacy_maintenance;
GRANT UPDATE (public_label,revoked_at) ON public.whisper_nickname_versions TO liyuanci_privacy_maintenance;


ALTER FUNCTION public.protect_interaction_block_policy() OWNER TO liyuanci_migrator;
REVOKE ALL ON FUNCTION public.protect_interaction_block_policy() FROM PUBLIC;
ALTER FUNCTION public.clear_held_whisper_comment(bytea,uuid,jsonb) OWNER TO liyuanci_migrator;
REVOKE ALL ON FUNCTION public.clear_held_whisper_comment(bytea,uuid,jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.clear_held_whisper_comment(bytea,uuid,jsonb) TO liyuanci_api;

GRANT UPDATE (suppressed) ON public.whisper_notification_refs TO liyuanci_privacy_maintenance;

-- 资料广场使用独立业务表；反馈不进入举报/证据域。
ALTER TABLE public.resource_categories OWNER TO liyuanci_migrator;
ALTER TABLE public.resource_materials OWNER TO liyuanci_migrator;
ALTER TABLE public.resource_feedback OWNER TO liyuanci_migrator;
ALTER TABLE public.resource_audits OWNER TO liyuanci_migrator;
REVOKE ALL ON public.resource_categories,public.resource_materials,public.resource_feedback,public.resource_audits FROM PUBLIC,liyuanci_api,liyuanci_admin_api,liyuanci_crisis_api,liyuanci_domain_worker,liyuanci_privacy_maintenance;
GRANT SELECT ON public.resource_categories,public.resource_materials TO liyuanci_api;
-- FOR UPDATE只授予版本列更新权限，学生没有资料正文或状态写权限。
GRANT UPDATE(version) ON public.resource_categories,public.resource_materials TO liyuanci_api;
GRANT SELECT,INSERT,UPDATE ON public.resource_categories,public.resource_materials TO liyuanci_admin_api;
GRANT SELECT,INSERT,UPDATE ON public.resource_feedback TO liyuanci_api;
GRANT SELECT,DELETE ON public.resource_feedback TO liyuanci_admin_api,liyuanci_privacy_maintenance;
DO $$ BEGIN
    IF to_regclass('public.feedback') IS NOT NULL THEN
        ALTER TABLE public.feedback OWNER TO liyuanci_migrator;
        GRANT SELECT (id,account_id,status) ON public.feedback TO liyuanci_api;
        GRANT SELECT (id,account_id), DELETE ON public.feedback TO liyuanci_privacy_maintenance;
    END IF;
END $$;
GRANT SELECT,INSERT ON public.resource_audits TO liyuanci_admin_api;
DROP POLICY IF EXISTS resource_categories_scope ON public.resource_categories;
CREATE POLICY resource_categories_scope ON public.resource_categories TO liyuanci_api,liyuanci_admin_api USING(true) WITH CHECK(true);
DROP POLICY IF EXISTS resource_materials_scope ON public.resource_materials;
CREATE POLICY resource_materials_scope ON public.resource_materials TO liyuanci_api,liyuanci_admin_api USING(true) WITH CHECK(true);
DROP POLICY IF EXISTS resource_feedback_student ON public.resource_feedback;
CREATE POLICY resource_feedback_student ON public.resource_feedback TO liyuanci_api USING(account_id::text=current_setting('app.resource_actor',true)) WITH CHECK(account_id::text=current_setting('app.resource_actor',true));
DROP POLICY IF EXISTS resource_feedback_maintenance ON public.resource_feedback;
CREATE POLICY resource_feedback_maintenance ON public.resource_feedback TO liyuanci_admin_api,liyuanci_privacy_maintenance USING(true) WITH CHECK(true);
DROP POLICY IF EXISTS resource_audits_admin ON public.resource_audits;
CREATE POLICY resource_audits_admin ON public.resource_audits TO liyuanci_admin_api USING(true) WITH CHECK(true);
GRANT DELETE ON public.command_receipts TO liyuanci_admin_api;
ALTER FUNCTION public.is_live_admin_session(bytea) OWNER TO liyuanci_migrator;
REVOKE ALL ON FUNCTION public.is_live_admin_session(bytea) FROM PUBLIC,liyuanci_api,liyuanci_admin_api,liyuanci_crisis_api,liyuanci_domain_worker,liyuanci_privacy_maintenance;
GRANT EXECUTE ON FUNCTION public.is_live_admin_session(bytea) TO liyuanci_api;
-- 标题与自定义报答沿用原内容的写入角色及审核权限。
GRANT UPDATE (avatar_url,identity_tags) ON public.accounts TO liyuanci_identity_maintenance;
GRANT UPDATE (public_title,public_reward_text) ON public.wish_versions TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE (public_title) ON public.whisper_post_versions TO liyuanci_api,liyuanci_domain_worker,liyuanci_admin_api,liyuanci_crisis_api,liyuanci_privacy_maintenance;
ALTER FUNCTION public.read_whisper_review_title(bytea,uuid) OWNER TO liyuanci_migrator;
GRANT EXECUTE ON FUNCTION public.read_whisper_review_title(bytea,uuid) TO liyuanci_admin_api;
ALTER TABLE public.module_guides OWNER TO liyuanci_migrator;
ALTER TABLE public.module_guide_acknowledgements OWNER TO liyuanci_migrator;
REVOKE ALL ON public.module_guides,public.module_guide_acknowledgements FROM PUBLIC;
GRANT SELECT ON public.module_guides TO liyuanci_api,liyuanci_admin_api;
GRANT UPDATE ON public.module_guides TO liyuanci_admin_api;
GRANT SELECT,INSERT,UPDATE ON public.module_guide_acknowledgements TO liyuanci_api;
GRANT SELECT,DELETE ON public.module_guide_acknowledgements TO liyuanci_privacy_maintenance;
DROP POLICY IF EXISTS module_guides_scope ON public.module_guides;
CREATE POLICY module_guides_scope ON public.module_guides TO liyuanci_api,liyuanci_admin_api USING(true) WITH CHECK(true);
DROP POLICY IF EXISTS module_guide_acknowledgements_scope ON public.module_guide_acknowledgements;
CREATE POLICY module_guide_acknowledgements_scope ON public.module_guide_acknowledgements TO liyuanci_api,liyuanci_privacy_maintenance USING(true) WITH CHECK(true);
ALTER TABLE public.account_avatars OWNER TO liyuanci_migrator;
REVOKE ALL ON public.account_avatars FROM PUBLIC;
GRANT SELECT,INSERT,UPDATE ON public.account_avatars TO liyuanci_api,liyuanci_identity_maintenance;
GRANT SELECT,UPDATE,DELETE ON public.account_avatars TO liyuanci_privacy_maintenance;
GRANT UPDATE (avatar_id,avatar_url) ON public.accounts TO liyuanci_identity_maintenance;
DROP POLICY IF EXISTS account_avatars_scope ON public.account_avatars;
CREATE POLICY account_avatars_scope ON public.account_avatars TO liyuanci_api,liyuanci_identity_maintenance,liyuanci_privacy_maintenance USING(true) WITH CHECK(true);
GRANT UPDATE (lifecycle_bound) ON public.command_receipts TO liyuanci_identity_maintenance;

-- 资料文件只经管理员绑定，学生读取元信息，清理器处理未引用对象。
ALTER TABLE public.resource_files OWNER TO liyuanci_migrator;
REVOKE ALL ON public.resource_files FROM PUBLIC;
GRANT SELECT ON public.resource_files TO liyuanci_api;
GRANT SELECT,INSERT,UPDATE ON public.resource_files TO liyuanci_admin_api;
GRANT SELECT,UPDATE ON public.resource_files TO liyuanci_privacy_maintenance;
GRANT SELECT ON public.resource_materials TO liyuanci_privacy_maintenance;
DROP POLICY IF EXISTS resource_files_scope ON public.resource_files;
CREATE POLICY resource_files_scope ON public.resource_files TO liyuanci_api,liyuanci_admin_api,liyuanci_privacy_maintenance USING(true) WITH CHECK(true);
ALTER FUNCTION public.resource_feedback_summary(uuid[]) OWNER TO liyuanci_migrator;
REVOKE ALL ON FUNCTION public.resource_feedback_summary(uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.resource_feedback_summary(uuid[]) TO liyuanci_api,liyuanci_admin_api;
DROP POLICY IF EXISTS resource_feedback_aggregate ON public.resource_feedback;
CREATE POLICY resource_feedback_aggregate ON public.resource_feedback FOR SELECT TO liyuanci_migrator USING(true);
DROP POLICY IF EXISTS resource_materials_aggregate ON public.resource_materials;
CREATE POLICY resource_materials_aggregate ON public.resource_materials FOR SELECT TO liyuanci_migrator USING(true);
DROP POLICY IF EXISTS resource_materials_cleanup ON public.resource_materials;
CREATE POLICY resource_materials_cleanup ON public.resource_materials FOR SELECT TO liyuanci_privacy_maintenance USING(true);

-- 展示字典由同一迁移身份拥有；隔离角色只读名称，审计不对学生开放。
ALTER TABLE public.display_dictionaries OWNER TO liyuanci_migrator;
ALTER TABLE public.display_dictionary_items OWNER TO liyuanci_migrator;
ALTER TABLE public.display_dictionary_actions OWNER TO liyuanci_migrator;
REVOKE ALL ON public.display_dictionaries,public.display_dictionary_items,public.display_dictionary_actions FROM PUBLIC;
GRANT SELECT ON public.display_dictionaries,public.display_dictionary_items TO liyuanci_api,liyuanci_admin_api;
GRANT UPDATE ON public.display_dictionaries,public.display_dictionary_items TO liyuanci_admin_api;
GRANT SELECT,INSERT ON public.display_dictionary_actions TO liyuanci_admin_api;
DROP POLICY IF EXISTS display_dictionaries_scope ON public.display_dictionaries;
CREATE POLICY display_dictionaries_scope ON public.display_dictionaries TO liyuanci_api,liyuanci_admin_api USING(true) WITH CHECK(true);
DROP POLICY IF EXISTS display_dictionary_items_scope ON public.display_dictionary_items;
CREATE POLICY display_dictionary_items_scope ON public.display_dictionary_items TO liyuanci_api,liyuanci_admin_api USING(true) WITH CHECK(true);
DROP POLICY IF EXISTS display_dictionary_actions_scope ON public.display_dictionary_actions;
CREATE POLICY display_dictionary_actions_scope ON public.display_dictionary_actions TO liyuanci_admin_api USING(true) WITH CHECK(true);

-- 包分配隔离权限夹具复用活动锁；应用内仍按当前会话、岗位及成员关系复核。
DO $$
DECLARE item text;
BEGIN
 FOREACH item IN ARRAY ARRAY['matchmaking_activities','matchmaking_enrollments','matchmaking_pairs','matchmaking_members','matchmaking_templates','matchmaking_tasks','matchmaking_opens','matchmaking_audits'] LOOP
  EXECUTE format('ALTER TABLE public.%I OWNER TO liyuanci_migrator',item);
  EXECUTE format('REVOKE ALL ON public.%I FROM PUBLIC',item);

 END LOOP;
END $$;

GRANT SELECT,UPDATE ON public.matchmaking_activities TO liyuanci_api,liyuanci_admin_api,liyuanci_privacy_maintenance;
GRANT INSERT ON public.matchmaking_activities TO liyuanci_admin_api;
GRANT SELECT,INSERT,UPDATE ON public.matchmaking_enrollments TO liyuanci_api;
GRANT SELECT,UPDATE ON public.matchmaking_enrollments TO liyuanci_admin_api;
GRANT SELECT,UPDATE ON public.matchmaking_pairs,public.matchmaking_members TO liyuanci_api;
GRANT SELECT,INSERT,UPDATE ON public.matchmaking_pairs,public.matchmaking_members TO liyuanci_admin_api;
GRANT SELECT,UPDATE,DELETE ON public.matchmaking_enrollments,public.matchmaking_pairs,public.matchmaking_members TO liyuanci_privacy_maintenance;
GRANT SELECT ON public.matchmaking_templates,public.matchmaking_tasks TO liyuanci_api;
GRANT SELECT,INSERT,DELETE ON public.matchmaking_templates TO liyuanci_admin_api;
GRANT SELECT,INSERT ON public.matchmaking_tasks TO liyuanci_admin_api;
GRANT SELECT,DELETE ON public.matchmaking_tasks,public.matchmaking_opens,public.matchmaking_audits TO liyuanci_privacy_maintenance;
GRANT SELECT,INSERT ON public.matchmaking_opens TO liyuanci_api;
GRANT INSERT ON public.matchmaking_audits TO liyuanci_api,liyuanci_admin_api;
GRANT SELECT ON public.matchmaking_audits TO liyuanci_admin_api;

-- 包分配发布创建会话；审核角色只能读取配对授权快照。
GRANT INSERT ON public.conversations TO liyuanci_admin_api;
GRANT SELECT ON public.matchmaking_activities,public.matchmaking_enrollments,public.matchmaking_pairs,public.matchmaking_members TO liyuanci_domain_worker,liyuanci_crisis_api;

-- 独立每日任务库只允许包分配运营侧读写。
ALTER TABLE public.matchmaking_task_library OWNER TO liyuanci_migrator;
REVOKE ALL ON public.matchmaking_task_library FROM PUBLIC;
GRANT SELECT,INSERT,UPDATE ON public.matchmaking_task_library TO liyuanci_admin_api;

ALTER TABLE public.matchmaking_profiles OWNER TO liyuanci_migrator;
REVOKE ALL ON public.matchmaking_profiles FROM PUBLIC;
GRANT SELECT,INSERT,UPDATE ON public.matchmaking_profiles TO liyuanci_api;

-- 理想型特质的隔离测试权限与生产单账号结构分开维护。
ALTER TABLE public.matchmaking_traits OWNER TO liyuanci_migrator;
ALTER TABLE public.matchmaking_trait_selections OWNER TO liyuanci_migrator;
REVOKE ALL ON public.matchmaking_traits, public.matchmaking_trait_selections FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON public.matchmaking_traits TO liyuanci_api, liyuanci_admin_api;
GRANT SELECT, INSERT, DELETE ON public.matchmaking_trait_selections TO liyuanci_api;
GRANT SELECT ON public.matchmaking_trait_selections TO liyuanci_admin_api;
GRANT SELECT, DELETE ON public.matchmaking_trait_selections TO liyuanci_privacy_maintenance;
ALTER TABLE public.matchmaking_trait_maintenance_audits OWNER TO liyuanci_migrator;
REVOKE ALL ON public.matchmaking_trait_maintenance_audits FROM PUBLIC;
GRANT SELECT, INSERT ON public.matchmaking_trait_maintenance_audits TO liyuanci_admin_api;

-- 批量账号锁复用原guard函数和同一授权角色，不扩大账号字段读取范围。
ALTER FUNCTION public.lock_command_accounts(uuid[]) OWNER TO liyuanci_migrator;
GRANT EXECUTE ON FUNCTION public.lock_command_accounts(uuid[]) TO liyuanci_api,liyuanci_admin_api,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_identity_maintenance,liyuanci_crisis_api;
ALTER TABLE public.matchmaking_auto_jobs OWNER TO liyuanci_migrator;
GRANT SELECT,INSERT,UPDATE ON public.matchmaking_auto_jobs TO liyuanci_admin_api,liyuanci_domain_worker;
GRANT SELECT,UPDATE,DELETE ON public.matchmaking_auto_jobs TO liyuanci_privacy_maintenance;

-- 本人教育资料与昵称同属资料编辑，窄身份只增加这三个字段的写入权。
GRANT UPDATE (enrollment_year,education_level,grade_override) ON public.accounts TO liyuanci_identity_maintenance;

-- 心愿图片与自动发布的隔离测试角色权限。
ALTER TABLE public.wish_images OWNER TO liyuanci_migrator;
ALTER TABLE public.wish_version_images OWNER TO liyuanci_migrator;
GRANT SELECT ON public.wish_images, public.wish_version_images TO liyuanci_api, liyuanci_admin_api, liyuanci_domain_worker, liyuanci_privacy_maintenance;
GRANT INSERT, UPDATE ON public.wish_images, public.wish_version_images TO liyuanci_api;
GRANT UPDATE, DELETE ON public.wish_images, public.wish_version_images TO liyuanci_privacy_maintenance;
GRANT UPDATE (first_published_at,published_at,expires_at,publish_intent,refresh_on_publish) ON public.wishes TO liyuanci_admin_api;

-- 内容互动扩展沿用领域隔离；浏览技术键不记录学生身份。
ALTER TABLE public.content_favorites OWNER TO liyuanci_migrator;
ALTER TABLE public.content_statistics OWNER TO liyuanci_migrator;
ALTER TABLE public.content_view_events OWNER TO liyuanci_migrator;
ALTER TABLE public.wish_comments OWNER TO liyuanci_migrator;
ALTER TABLE public.wish_comment_versions OWNER TO liyuanci_migrator;
ALTER TABLE public.content_comment_notices OWNER TO liyuanci_migrator;
GRANT SELECT ON public.content_favorites,public.content_statistics,public.content_view_events,public.wish_comments,public.wish_comment_versions,public.content_comment_notices TO liyuanci_api,liyuanci_admin_api,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_crisis_api;
GRANT INSERT,UPDATE,DELETE ON public.content_favorites,public.content_statistics,public.content_view_events TO liyuanci_api;
GRANT INSERT,UPDATE ON public.wish_comments,public.wish_comment_versions TO liyuanci_api;
GRANT UPDATE ON public.wish_comments,public.wish_comment_versions TO liyuanci_admin_api,liyuanci_domain_worker,liyuanci_crisis_api;
GRANT INSERT ON public.content_comment_notices TO liyuanci_admin_api,liyuanci_domain_worker;
GRANT UPDATE,DELETE ON public.content_favorites,public.content_statistics,public.content_view_events,public.wish_comments,public.wish_comment_versions,public.content_comment_notices TO liyuanci_privacy_maintenance;
GRANT UPDATE(comments_open,comments_epoch) ON public.wishes TO liyuanci_api;
GRANT SELECT ON public.wordlist_entries TO liyuanci_domain_worker;
ALTER FUNCTION public.fill_whisper_notification_recipient() OWNER TO liyuanci_migrator;

-- 回复上下文只增加公开资格字段读取，不开放原稿与恢复密文。
GRANT SELECT(root_comment_id,reply_to_comment_id) ON public.whisper_comments TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT SELECT(public_body,public_identity) ON public.whisper_comment_versions TO liyuanci_admin_api,liyuanci_crisis_api;

-- 本人阅读位置随会话或账号级联删除，业务 API 仅能经领域鉴权推进。
ALTER TABLE public.conversation_reads OWNER TO liyuanci_migrator;
GRANT SELECT, INSERT, UPDATE ON public.conversation_reads TO liyuanci_api;
GRANT SELECT, DELETE ON public.conversation_reads TO liyuanci_privacy_maintenance;

-- 随机资料允许普通接口抽取与读取图片，只有后台接口维护并保留审计。
ALTER TABLE public.random_profile_images OWNER TO liyuanci_migrator;
ALTER TABLE public.random_profile_avatars OWNER TO liyuanci_migrator;
ALTER TABLE public.random_profile_words OWNER TO liyuanci_migrator;
ALTER TABLE public.random_profile_actions OWNER TO liyuanci_migrator;
GRANT SELECT ON public.random_profile_images,public.random_profile_avatars,public.random_profile_words TO liyuanci_api;
GRANT SELECT,INSERT ON public.random_profile_images,public.random_profile_actions TO liyuanci_admin_api;
GRANT SELECT,INSERT,UPDATE ON public.random_profile_avatars,public.random_profile_words TO liyuanci_admin_api;

-- 学习目录权限仅供隔离角色矩阵；正式运行继续使用受限单应用身份与领域鉴权。
ALTER TABLE public.learning_colleges OWNER TO liyuanci_migrator;
ALTER TABLE public.learning_teachers OWNER TO liyuanci_migrator;
ALTER TABLE public.learning_courses OWNER TO liyuanci_migrator;
ALTER TABLE public.learning_offerings OWNER TO liyuanci_migrator;
ALTER TABLE public.learning_entries OWNER TO liyuanci_migrator;
ALTER TABLE public.learning_entry_categories OWNER TO liyuanci_migrator;
ALTER TABLE public.learning_style_votes OWNER TO liyuanci_migrator;
GRANT SELECT ON public.learning_colleges,public.learning_teachers,public.learning_courses,
    public.learning_offerings,public.learning_entries,public.learning_entry_categories
    TO liyuanci_api,liyuanci_admin_api;
GRANT INSERT,UPDATE ON public.learning_colleges,public.learning_teachers,public.learning_courses,
    public.learning_offerings,public.learning_entries TO liyuanci_admin_api;
GRANT INSERT,DELETE ON public.learning_entry_categories TO liyuanci_admin_api;
DROP POLICY IF EXISTS application_account ON public.learning_style_votes;
DROP POLICY IF EXISTS learning_votes_student ON public.learning_style_votes;
CREATE POLICY learning_votes_student ON public.learning_style_votes TO liyuanci_api
    USING(account_id::text=current_setting('app.resource_actor',true))
    WITH CHECK(account_id::text=current_setting('app.resource_actor',true));
DROP POLICY IF EXISTS learning_votes_maintenance ON public.learning_style_votes;
CREATE POLICY learning_votes_maintenance ON public.learning_style_votes TO liyuanci_privacy_maintenance USING(true);
DROP POLICY IF EXISTS learning_votes_aggregate ON public.learning_style_votes;
CREATE POLICY learning_votes_aggregate ON public.learning_style_votes FOR SELECT TO liyuanci_migrator USING(true);
GRANT SELECT,INSERT,UPDATE ON public.learning_style_votes TO liyuanci_api;
GRANT SELECT,DELETE ON public.learning_style_votes TO liyuanci_privacy_maintenance;
GRANT SELECT ON public.learning_style_votes TO liyuanci_migrator;
ALTER FUNCTION public.learning_style_summary(uuid) OWNER TO liyuanci_migrator;
REVOKE ALL ON FUNCTION public.learning_style_summary(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.learning_style_summary(uuid) TO liyuanci_api;

-- 学生仅能读取本人的申请和操作序号。后台计票绑定经审批锁定的申请人。
ALTER TABLE public.learning_applications OWNER TO liyuanci_migrator;
ALTER TABLE public.learning_style_intents OWNER TO liyuanci_migrator;
DROP POLICY IF EXISTS application_account ON public.learning_applications;
DROP POLICY IF EXISTS learning_application_student ON public.learning_applications;
CREATE POLICY learning_application_student ON public.learning_applications TO liyuanci_api
    USING (applicant_id::text=current_setting('app.resource_actor',true))
    WITH CHECK (applicant_id::text=current_setting('app.resource_actor',true));
DROP POLICY IF EXISTS learning_application_staff ON public.learning_applications;
CREATE POLICY learning_application_staff ON public.learning_applications TO liyuanci_admin_api,liyuanci_privacy_maintenance USING(true);
GRANT SELECT,INSERT ON public.learning_applications TO liyuanci_api;
GRANT SELECT,UPDATE ON public.learning_applications TO liyuanci_admin_api;
GRANT SELECT,DELETE ON public.learning_applications TO liyuanci_privacy_maintenance;
DROP POLICY IF EXISTS application_account ON public.learning_style_intents;
DROP POLICY IF EXISTS learning_intent_student ON public.learning_style_intents;
CREATE POLICY learning_intent_student ON public.learning_style_intents TO liyuanci_api
    USING (account_id::text=current_setting('app.resource_actor',true))
    WITH CHECK (account_id::text=current_setting('app.resource_actor',true));
DROP POLICY IF EXISTS learning_intent_staff ON public.learning_style_intents;
CREATE POLICY learning_intent_staff ON public.learning_style_intents FOR SELECT TO liyuanci_admin_api
    USING (account_id::text=current_setting('app.learning_applicant',true));
DROP POLICY IF EXISTS learning_intent_cleanup ON public.learning_style_intents;
CREATE POLICY learning_intent_cleanup ON public.learning_style_intents TO liyuanci_privacy_maintenance USING(true);
GRANT SELECT,INSERT,UPDATE ON public.learning_style_intents TO liyuanci_api;
GRANT SELECT ON public.learning_style_intents TO liyuanci_admin_api;
GRANT SELECT,DELETE ON public.learning_style_intents TO liyuanci_privacy_maintenance;
DROP POLICY IF EXISTS learning_votes_review ON public.learning_style_votes;
CREATE POLICY learning_votes_review ON public.learning_style_votes TO liyuanci_admin_api
    USING(account_id::text=current_setting('app.learning_applicant',true))
    WITH CHECK(account_id::text=current_setting('app.learning_applicant',true));
GRANT SELECT,INSERT,UPDATE ON public.learning_style_votes TO liyuanci_admin_api;
DROP POLICY IF EXISTS learning_audit_cleanup ON public.resource_audits;
CREATE POLICY learning_audit_cleanup ON public.resource_audits TO liyuanci_privacy_maintenance
    USING(operation LIKE 'learning.application.%' OR operation LIKE 'learning.comment.%' OR operation LIKE 'learning.course.comment.%');
GRANT SELECT,DELETE ON public.resource_audits TO liyuanci_privacy_maintenance;

-- 独立账号清理身份可移除已注销学生的任课评论。
ALTER TABLE public.learning_offering_comments OWNER TO liyuanci_migrator;
DROP POLICY IF EXISTS application_account ON public.learning_offering_comments;
DROP POLICY IF EXISTS learning_offering_comments_cleanup ON public.learning_offering_comments;
CREATE POLICY learning_offering_comments_cleanup ON public.learning_offering_comments TO liyuanci_privacy_maintenance USING(true);
GRANT SELECT,DELETE ON public.learning_offering_comments TO liyuanci_privacy_maintenance;

-- 隔离夹具把各来源的写权限拆给不同身份。让触发器按安装者权限维护内置索引，
-- 写入者不能调用维护函数直接枚举或修改另一来源，读 API 只能读候选及就绪标记。
ALTER TABLE public.content_hashtags OWNER TO liyuanci_migrator;
ALTER TABLE public.content_hashtag_backfill OWNER TO liyuanci_migrator;
ALTER FUNCTION public.content_hashtag_words(text) OWNER TO liyuanci_migrator;
ALTER FUNCTION public.refresh_content_hashtags(text,uuid) OWNER TO liyuanci_migrator;
ALTER FUNCTION public.sync_content_hashtags() OWNER TO liyuanci_migrator;
ALTER FUNCTION public.sync_content_hashtags() SECURITY DEFINER;
ALTER FUNCTION public.sync_content_hashtags() SET search_path TO pg_catalog;
REVOKE ALL ON FUNCTION public.refresh_content_hashtags(text,uuid) FROM PUBLIC;
GRANT SELECT ON public.content_hashtags,public.content_hashtag_backfill TO liyuanci_api;

-- 独立话题沿用版本表的候选密文与已审读写边界。后台展示只需已审列。
GRANT SELECT(public_topics,public_title_topics) ON public.whisper_post_versions TO liyuanci_admin_api,liyuanci_crisis_api;
GRANT UPDATE(public_topics,public_title_topics) ON public.wish_versions,public.story_versions,public.whisper_post_versions TO liyuanci_admin_api,liyuanci_domain_worker,liyuanci_crisis_api;
ALTER FUNCTION public.clear_unpublished_topics() OWNER TO liyuanci_migrator;
ALTER FUNCTION public.version_topic_words(jsonb,text) OWNER TO liyuanci_migrator;

-- 运营可读已审标题、正文、公开署名；互动人、匿名映射、私有稿件及证据仍分开受限。
GRANT SELECT(public_title,public_body,public_identity) ON public.whisper_post_versions TO liyuanci_admin_api;
ALTER FUNCTION public.admin_wish_support_count(uuid) OWNER TO liyuanci_migrator;
ALTER FUNCTION public.admin_whisper_hug_count(uuid,timestamptz) OWNER TO liyuanci_migrator;
ALTER FUNCTION public.admin_whisper_has_alias(text,uuid) OWNER TO liyuanci_migrator;
GRANT EXECUTE ON FUNCTION public.admin_wish_support_count(uuid),public.admin_whisper_hug_count(uuid,timestamptz),public.admin_whisper_has_alias(text,uuid) TO liyuanci_admin_api;

-- 游客读取公开的投稿二维码，资料运营岗位可以原子替换当前图片。
ALTER TABLE public.resource_submission_qr OWNER TO liyuanci_migrator;
GRANT SELECT ON public.resource_submission_qr TO liyuanci_api;
GRANT SELECT, INSERT, UPDATE ON public.resource_submission_qr TO liyuanci_admin_api;

-- 旧隔离权限夹具覆盖带图草稿、审核读取及注销后的对象回收。
DO $$ BEGIN
    IF to_regclass('public.whisper_images') IS NOT NULL THEN
        ALTER TABLE public.whisper_images OWNER TO liyuanci_migrator;
        ALTER TABLE public.whisper_version_images OWNER TO liyuanci_migrator;
        GRANT SELECT ON public.whisper_images,public.whisper_version_images TO liyuanci_api,liyuanci_admin_api,liyuanci_crisis_api,liyuanci_domain_worker,liyuanci_privacy_maintenance;
        GRANT INSERT,UPDATE ON public.whisper_images TO liyuanci_api;
        GRANT SELECT,INSERT,DELETE ON public.whisper_version_images TO liyuanci_api;
        GRANT UPDATE ON public.whisper_images TO liyuanci_domain_worker;
        GRANT UPDATE,DELETE ON public.whisper_images TO liyuanci_privacy_maintenance;
    END IF;
END $$;

-- 旧隔离权限夹具覆盖公开发布认证策略与超管变更。
DO $$ BEGIN
    IF to_regclass('public.content_publishing_policy') IS NOT NULL THEN
        ALTER TABLE public.content_publishing_policy OWNER TO liyuanci_migrator;
        ALTER TABLE public.content_publishing_policy_actions OWNER TO liyuanci_migrator;
        GRANT SELECT ON public.content_publishing_policy TO liyuanci_api,liyuanci_admin_api,liyuanci_identity_maintenance;
        GRANT UPDATE ON public.content_publishing_policy TO liyuanci_admin_api;
        GRANT SELECT,INSERT ON public.content_publishing_policy_actions TO liyuanci_admin_api;
        GRANT SELECT(verification_waiver_version) ON public.whisper_post_versions TO liyuanci_admin_api,liyuanci_crisis_api;
        GRANT UPDATE(verification_waiver_version) ON public.whisper_post_versions TO liyuanci_api;
        GRANT UPDATE(admitted_unverified) ON public.command_receipts TO liyuanci_api;
    END IF;
END $$;

-- 迁移身份应能持排他锁检查并回退全部社区结构；这里只转换测试库属主。
DO $$
DECLARE
    relation text;
BEGIN
    FOREACH relation IN ARRAY ARRAY[
        'content_visibility_actions',
        'collection_events', 'community_home_banners', 'collection_submissions',
        'community_banner_assets', 'community_banner_asset_images', 'community_home_heroes',
        'collection_submission_actions', 'collection_configuration_actions',
        'share_config_state', 'share_config_releases',
        'community_guides', 'community_guide_attempts', 'community_guide_images',
        'community_guide_likes', 'community_guide_comments',
        'community_guide_recommendation_settings', 'community_guide_actions',
        'anonymous_code_watermark'
    ] LOOP
        IF to_regclass(format('public.%I', relation)) IS NOT NULL THEN
            EXECUTE format('ALTER TABLE public.%I OWNER TO liyuanci_migrator', relation);
        END IF;
    END LOOP;
END $$;

-- 取码只需要读取已发布配置，隔离账号不应取得草稿和发布权限。
DO $$ BEGIN
    IF to_regclass('public.share_config_state') IS NOT NULL THEN
        GRANT SELECT (id,live_revision) ON public.share_config_state TO liyuanci_api;
        GRANT SELECT (revision,config) ON public.share_config_releases TO liyuanci_api;
    END IF;
END $$;

-- 隔离权限测试使用最小权限账号清理新增攻略和活动收件关系。
GRANT SELECT, DELETE ON public.community_guides, public.community_guide_attempts,
    public.community_guide_images, public.community_guide_likes, public.community_guide_comments,
    public.community_guide_actions, public.collection_submissions
    TO liyuanci_privacy_maintenance;
GRANT UPDATE (version) ON public.community_guides TO liyuanci_privacy_maintenance;
GRANT UPDATE (author_id, status, body, reason, decided_by, hidden, version)
    ON public.community_guide_comments TO liyuanci_privacy_maintenance;

-- 隔离角色复验运营可见性、心愿精确改稿和匿名恢复，不扩展其他表的权限。
DO $$ BEGIN
    IF EXISTS (SELECT FROM pg_attribute WHERE attrelid='public.command_receipts'::regclass AND attname='result_version_ref' AND NOT attisdropped) THEN
        GRANT UPDATE(result_version_ref, result_version) ON public.command_receipts TO liyuanci_admin_api;
    END IF;
    IF to_regclass('public.content_visibility_actions') IS NOT NULL THEN
        GRANT SELECT,INSERT ON public.content_visibility_actions TO liyuanci_admin_api;
        GRANT UPDATE(operational_hidden,visibility_revision) ON public.wishes,public.whisper_posts TO liyuanci_admin_api;
        GRANT SELECT(operational_hidden,visibility_revision) ON public.whisper_posts TO liyuanci_admin_api;
        GRANT SELECT(operational_hidden) ON public.whisper_posts TO liyuanci_crisis_api;
    END IF;
    IF EXISTS (SELECT FROM pg_attribute WHERE attrelid='public.wishes'::regclass AND attname='revision_content_version' AND NOT attisdropped) THEN
        GRANT UPDATE(current_content_version,revision_content_version,agreement_since_version,comments_epoch) ON public.wishes TO liyuanci_admin_api;
    END IF;
    IF to_regclass('public.anonymous_code_watermark') IS NOT NULL THEN
        GRANT SELECT,UPDATE(generation) ON public.anonymous_code_watermark TO liyuanci_api;
    END IF;
END $$;

DO $$
BEGIN
    IF to_regclass('public.comment_seals') IS NOT NULL THEN
        ALTER TABLE public.comment_seals OWNER TO liyuanci_migrator;
        REVOKE SELECT ON public.wish_comment_versions FROM liyuanci_admin_api,liyuanci_crisis_api;
        GRANT SELECT(comment_id,content_version,content_registry_id,body_cipher,public_body,review_task_id,created_at,
             verification_waiver_version,comment_experience,identity_mode,dictionary_version,nickname_version,public_identity)
             ON public.wish_comment_versions TO liyuanci_admin_api,liyuanci_crisis_api;
        REVOKE UPDATE ON public.wish_comment_versions FROM liyuanci_api,liyuanci_admin_api,liyuanci_crisis_api,liyuanci_domain_worker;
        GRANT UPDATE(public_body,public_identity) ON public.wish_comment_versions
             TO liyuanci_api,liyuanci_admin_api,liyuanci_crisis_api,liyuanci_domain_worker;
        GRANT UPDATE(review_task_id) ON public.wish_comment_versions TO liyuanci_crisis_api;
        GRANT UPDATE(projection_cipher) ON public.moderation_scans TO liyuanci_domain_worker;
        GRANT SELECT,INSERT ON public.comment_seals TO liyuanci_api;
        GRANT SELECT,INSERT,DELETE ON public.comment_seals TO liyuanci_privacy_maintenance;
        GRANT UPDATE(result_version_ref,result_version) ON public.command_receipts TO liyuanci_api;
        GRANT UPDATE(identity_mode,dictionary_version) ON public.whisper_comment_versions TO liyuanci_privacy_maintenance;
        ALTER FUNCTION public.clear_held_wish_comment(bytea,uuid,jsonb) OWNER TO liyuanci_migrator;
        GRANT EXECUTE ON FUNCTION public.clear_held_wish_comment(bytea,uuid,jsonb) TO liyuanci_api;
    END IF;
END $$;

DO $$
BEGIN
    IF to_regclass('public.care_resource_versions') IS NOT NULL THEN
        ALTER TABLE public.care_resource_versions OWNER TO liyuanci_migrator;
        GRANT SELECT, INSERT ON public.care_resource_versions TO liyuanci_admin_api, liyuanci_admin_maintenance;
        GRANT SELECT ON public.care_resource_versions TO liyuanci_api, liyuanci_worker, liyuanci_domain_worker;
    END IF;
END $$;

-- 复核自动与人工审核首次公开的写入权限。
DO $$
BEGIN
    IF EXISTS (SELECT FROM pg_attribute WHERE attrelid='public.whisper_posts'::regclass AND attname='first_published_at' AND NOT attisdropped) THEN
        GRANT SELECT(id,owner_id,first_published_at) ON public.community_guides TO liyuanci_admin_api;
        GRANT SELECT(first_published_at), UPDATE(first_published_at) ON public.whisper_posts
            TO liyuanci_admin_api, liyuanci_crisis_api, liyuanci_domain_worker;
    END IF;
END $$;

-- 对象清理进度仅供隐私工作进程读取和更新。
ALTER TABLE public.deletion_object_items OWNER TO liyuanci_migrator;
REVOKE ALL ON public.deletion_object_items FROM PUBLIC;
GRANT SELECT,INSERT,UPDATE,DELETE ON public.deletion_object_items TO liyuanci_privacy_maintenance;
DROP POLICY IF EXISTS deletion_object_scope ON public.deletion_object_items;
CREATE POLICY deletion_object_scope ON public.deletion_object_items TO liyuanci_privacy_maintenance USING(true) WITH CHECK(true);

DO $$
BEGIN
    IF to_regclass('public.learning_course_comments') IS NOT NULL THEN
        ALTER TABLE public.learning_course_comments OWNER TO liyuanci_migrator;
        DROP POLICY IF EXISTS application_account ON public.learning_course_comments;
        DROP POLICY IF EXISTS learning_course_comments_cleanup ON public.learning_course_comments;
        CREATE POLICY learning_course_comments_cleanup ON public.learning_course_comments TO liyuanci_privacy_maintenance USING(true);
        DROP POLICY IF EXISTS course_disable ON public.learning_course_comments;
        CREATE POLICY course_disable ON public.learning_course_comments TO liyuanci_admin_api USING(true);
        GRANT SELECT(course_id,status,version),UPDATE(version) ON public.learning_course_comments TO liyuanci_admin_api;
        GRANT SELECT,DELETE ON public.learning_course_comments TO liyuanci_privacy_maintenance;
    END IF;
END $$;

ALTER TABLE public.student_media_reservations OWNER TO liyuanci_migrator;
REVOKE ALL ON public.student_media_reservations FROM PUBLIC;
GRANT SELECT,INSERT,UPDATE ON public.student_media_reservations TO liyuanci_api,liyuanci_identity_maintenance;
GRANT SELECT,UPDATE,DELETE ON public.student_media_reservations TO liyuanci_privacy_maintenance;
DROP POLICY IF EXISTS student_media_reservations_scope ON public.student_media_reservations;
CREATE POLICY student_media_reservations_scope ON public.student_media_reservations TO liyuanci_api,liyuanci_identity_maintenance,liyuanci_privacy_maintenance USING(true) WITH CHECK(true);

-- 期次读者可在事务中取得共享行锁，配置变更仅允许后台测试身份。
DO $$
BEGIN
    IF to_regclass('public.task_box_events') IS NOT NULL THEN
        ALTER TABLE public.task_box_events OWNER TO liyuanci_migrator;
        DROP POLICY IF EXISTS application_account ON public.task_box_events;
        DROP POLICY IF EXISTS task_box_read ON public.task_box_events;
        DROP POLICY IF EXISTS task_box_manage ON public.task_box_events;
        CREATE POLICY task_box_read ON public.task_box_events FOR SELECT
            TO liyuanci_api,liyuanci_domain_worker,liyuanci_crisis_api,liyuanci_privacy_maintenance USING(true);
        CREATE POLICY task_box_manage ON public.task_box_events TO liyuanci_admin_api USING(true) WITH CHECK(true);
        GRANT SELECT ON public.task_box_events TO liyuanci_api,liyuanci_domain_worker,liyuanci_crisis_api,liyuanci_privacy_maintenance;
        GRANT SELECT,INSERT,UPDATE ON public.task_box_events TO liyuanci_admin_api;
        GRANT UPDATE(version) ON public.task_box_events TO liyuanci_api,liyuanci_domain_worker;
        DROP POLICY IF EXISTS task_box_lock ON public.task_box_events;
        CREATE POLICY task_box_lock ON public.task_box_events FOR UPDATE TO liyuanci_api,liyuanci_domain_worker USING(true) WITH CHECK(false);
    END IF;
END $$;

-- 旧版隔离夹具支持注销时回收任务盒及其关联数据。
DO $$
BEGIN
    IF to_regclass('public.task_box_entries') IS NOT NULL THEN
        IF to_regprocedure('public.guard_task_box_entry()') IS NOT NULL THEN
            ALTER FUNCTION public.guard_task_box_entry() OWNER TO liyuanci_migrator;
            REVOKE ALL ON FUNCTION public.guard_task_box_entry() FROM PUBLIC;
        END IF;
        ALTER TABLE public.task_box_entries OWNER TO liyuanci_migrator;
        ALTER TABLE public.task_box_logs OWNER TO liyuanci_migrator;
        DROP POLICY IF EXISTS application_account ON public.task_box_entries;
        DROP POLICY IF EXISTS application_account ON public.task_box_logs;
        DROP POLICY IF EXISTS task_box_content_scope ON public.task_box_entries;
        DROP POLICY IF EXISTS task_box_log_scope ON public.task_box_logs;
        CREATE POLICY task_box_content_scope ON public.task_box_entries TO liyuanci_api,liyuanci_admin_api,liyuanci_domain_worker,liyuanci_privacy_maintenance USING(true) WITH CHECK(true);
        CREATE POLICY task_box_log_scope ON public.task_box_logs TO liyuanci_admin_api,liyuanci_privacy_maintenance USING(true) WITH CHECK(true);
        GRANT SELECT, INSERT, UPDATE ON public.task_box_entries TO liyuanci_api,liyuanci_admin_api,liyuanci_domain_worker;
        GRANT SELECT, UPDATE, DELETE ON public.task_box_entries TO liyuanci_privacy_maintenance;
        GRANT SELECT, INSERT ON public.task_box_logs TO liyuanci_admin_api;
        GRANT SELECT, DELETE ON public.task_box_logs TO liyuanci_privacy_maintenance;
    END IF;
END $$;

-- 任务盒治理、注销和发起在同一心愿事务中维护占位。
DO $$
BEGIN
    IF to_regclass('public.task_box_owner_slots') IS NOT NULL THEN
        ALTER TABLE public.task_box_owner_slots OWNER TO liyuanci_migrator;
        ALTER VIEW public.active_box_wishes OWNER TO liyuanci_migrator;
        ALTER FUNCTION public.sync_box_owner_slot() OWNER TO liyuanci_migrator;
        DROP POLICY IF EXISTS application_account ON public.task_box_owner_slots;
        DROP POLICY IF EXISTS box_slot_scope ON public.task_box_owner_slots;
        CREATE POLICY box_slot_scope ON public.task_box_owner_slots TO liyuanci_api,liyuanci_admin_api,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_crisis_api USING(true) WITH CHECK(true);
        GRANT SELECT,INSERT,DELETE ON public.task_box_owner_slots TO liyuanci_api,liyuanci_admin_api,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_crisis_api;
        GRANT SELECT ON public.active_box_wishes TO liyuanci_api,liyuanci_admin_api,liyuanci_domain_worker,liyuanci_privacy_maintenance,liyuanci_crisis_api;
    END IF;
END $$;
