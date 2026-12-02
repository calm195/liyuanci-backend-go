-- 仅供隔离数据库。所有对象使用同一个专属 UUID 前缀，重复执行将整体回滚。
DO $fixture$
DECLARE
    prefix constant text := 'dc020043-0000-4000-8000-';
    owner_id uuid := (prefix||'000000000001')::uuid;
    obj uuid;
    reg uuid;
    task uuid;
    t timestamptz := transaction_timestamp();
    i integer;
BEGIN
    INSERT INTO public.accounts(id,verification,nickname) VALUES(owner_id,'verified','校园联调同学（合成）');
    FOR i IN 1..2 LOOP
        obj := (prefix||lpad((10+i)::text,12,'0'))::uuid;
        reg := (prefix||lpad((20+i)::text,12,'0'))::uuid;
        task := (prefix||lpad((30+i)::text,12,'0'))::uuid;
        INSERT INTO public.wishes(id,owner_id,state,current_content_version,category,campus,expires_at,published_at,first_published_at,current_story_version)
            VALUES(obj,owner_id,CASE i WHEN 1 THEN 'published' ELSE 'fulfilled' END,1,'help','wushan',t+interval '7 days',t,t,i-1);
        INSERT INTO public.content_registry(id,kind,entity_id,content_version,author_id,status,school_related,school_detection_version,school_detection_state)
            VALUES(reg,'wish',obj,1,owner_id,'approved',false,'synthetic','completed');
        INSERT INTO public.moderation_tasks(id,content_id,content_version,subject_epoch,restriction_epoch,status,decision)
            VALUES(task,reg,1,1,1,'approved','approved');
        INSERT INTO public.wish_versions(wish_id,content_version,body_cipher,public_title,public_body,moderation_status,school_related,school_detection_version,school_detection_state,review_task_id)
            VALUES(obj,1,'{}',CASE i WHEN 1 THEN '#校园联调 一起去图书馆' ELSE '想找到一起复习的伙伴' END,'周末一起读书。＃校园联调','approved',false,'synthetic','completed',task);
    END LOOP;
    INSERT INTO public.content_registry(id,kind,entity_id,content_version,author_id,status,school_related,school_detection_version,school_detection_state)
        VALUES((prefix||'000000000023')::uuid,'story',obj,1,owner_id,'approved',false,'synthetic','completed');
    INSERT INTO public.moderation_tasks(id,content_id,content_version,subject_epoch,hold_epoch,restriction_epoch,status,decision)
        VALUES((prefix||'000000000033')::uuid,(prefix||'000000000023')::uuid,1,1,1,1,'approved','approved');
    INSERT INTO public.story_versions(wish_id,story_version,author_id,body_cipher,public_body,moderation_status,school_related,school_detection_version,school_detection_state,review_task_id,published_at)
        VALUES(obj,1,owner_id,'{}','今天如约见到了研友。#校园联调','approved',false,'synthetic','completed',(prefix||'000000000033')::uuid,t);
    INSERT INTO public.privacy_holds(id,target_kind,target_id,hold_epoch,required_content_version,status,released_at)
        VALUES((prefix||'000000000041')::uuid,'story',obj,1,1,'released',t);

    -- 相同公开时间、相同 UUID 但来源不同，必须作为两条内容返回。
    obj := (prefix||'000000000011')::uuid;
    reg := (prefix||'000000000024')::uuid;
    task := (prefix||'000000000034')::uuid;
    INSERT INTO public.content_registry(id,kind,entity_id,content_version,author_id,status,school_related,school_detection_version,school_detection_state)
        VALUES(reg,'whisper_post',obj,1,owner_id,'approved',false,'synthetic','completed');
    INSERT INTO public.moderation_tasks(id,content_id,content_version,subject_epoch,restriction_epoch,status,decision)
        VALUES(task,reg,1,1,0,'approved','approved');
    INSERT INTO public.whisper_posts(id,owner_id,published_content_version,review_state,publish_intent,published_at)
        VALUES(obj,owner_id,1,'approved',true,t);
    INSERT INTO public.whisper_post_versions(post_id,content_version,content_registry_id,body_cipher,identity_mode,identity_cipher,review_state,review_task_id,public_identity,public_title,public_body,school_related,notice_codes)
        VALUES(obj,1,reg,'{}','anonymous','{}','approved',task,'{"mode":"anonymous","label":"小鲤鱼","tags":null,"is_author":true}','今天的自习结束了','终于做完最后一道题。#校园联调',false,'[]');
    INSERT INTO public.whisper_aliases(post_id,actor_id,label) VALUES(obj,owner_id,'小鲤鱼');
END $fixture$;
