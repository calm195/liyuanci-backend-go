package wish

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlog "gorm.io/gorm/logger"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/migration"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

type lifecycleFixture struct {
	t            *testing.T
	root         *gorm.DB
	service      *Service
	owner, token string
}

type lifecycleGrades struct{ version int64 }

// TestPostgresNamedWishProfileTags 验证署名标签来源、已审核投影和全局隐藏优先级。
func TestPostgresNamedWishProfileTags(t *testing.T) {
	ctx := context.Background()
	f := lifecycleSetup(t)
	s := f.service
	f.exec(`UPDATE public.accounts SET identity_tags='{"campus":"wushan","gender":"female"}',
		enrollment_year=2023,education_level='doctor',grade_override='doctoral_2' WHERE id=?`, f.owner)
	in := draftInput()
	in.IdentityTagsFromProfile = true
	in.IdentityTags = &IdentityTags{Campus: pointer("university_town")}
	if _, err := s.Create(ctx, f.token, uuid.NewString(), "contradictory-tags", in); !errors.Is(err, command.ErrInvalid) {
		t.Fatal("个人资料与手动标签不能混用", err)
	}
	in.IdentityTags = nil
	created, err := s.Create(ctx, f.token, uuid.NewString(), "named", in)
	if err != nil {
		t.Fatal(err)
	}
	readTags := func(id string) IdentityTags {
		t.Helper()
		own, failure := s.Detail(ctx, f.token, "own", id)
		if failure != nil || own.OwnContent == nil || own.OwnContent.IdentityTags == nil {
			t.Fatal("缺少本人草稿标签", failure)
		}
		return *own.OwnContent.IdentityTags
	}
	if tags := readTags(created.ID); tags.Campus == nil || *tags.Campus != "wushan" ||
		tags.Gender == nil || *tags.Gender != "female" || tags.Grade == nil || *tags.Grade != "doctoral_2" {
		t.Fatal("署名草稿标签应来自个人资料", tags)
	}
	f.exec(`UPDATE public.accounts SET identity_tags='{"campus":"international","gender":"undisclosed"}' WHERE id=?`, f.owner)
	updated, err := s.Update(ctx, f.token, uuid.NewString(), "refresh-profile", created.ID, UpdateInput{ContentInput: in, ExpectedVersion: created.Version})
	if err != nil {
		t.Fatal(err)
	}
	tags := readTags(updated.ID)
	if tags.Campus == nil || *tags.Campus != "international" || tags.Gender != nil || tags.Grade == nil || *tags.Grade != "doctoral_2" {
		t.Fatal("修改稿应重新快照，保密性别不公开", tags)
	}
	if _, err = s.SubmitForPublication(ctx, f.token, uuid.NewString(), "submit-profile", updated.ID, updated.Version, updated.ContentVersion); err != nil {
		t.Fatal(err)
	}
	f.approve(updated.ID, false)
	approved, err := json.Marshal(tags)
	if err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE public.wish_versions SET identity_tags=?::jsonb WHERE wish_id=? AND content_version=?", string(approved), updated.ID, updated.ContentVersion)
	if err = f.root.Transaction(func(db *gorm.DB) error {
		_, failure := ApplyApprovedPublication(ctx, db, updated.ID, updated.ContentVersion)
		return failure
	}); err != nil {
		t.Fatal(err)
	}
	public, err := s.Detail(ctx, "", "public", updated.ID)
	if err != nil || public.Public == nil || public.Public.Author.GradeLabel != "博二" || !public.Public.Author.ProfileAvailable {
		t.Fatal("署名应公开已审标签及主页", public, err)
	}
	f.exec("UPDATE public.accounts SET hide_identity_tags=true WHERE id=?", f.owner)
	public, err = s.Detail(ctx, "", "hidden", updated.ID)
	if err != nil || public.Public == nil || public.Public.Author.IdentityTags != (IdentityTags{}) || public.Public.Author.GradeLabel != "" {
		t.Fatal("全局隐藏后不得投影身份标签", public, err)
	}
	current, err := resolveCreated(ctx, f.root, updated.ID, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Withdraw(ctx, f.token, uuid.NewString(), "withdraw-profile-fixture", updated.ID, current.Version); err != nil {
		t.Fatal(err)
	}
}

func (g *lifecycleGrades) Allows(_ context.Context, grade string) (bool, error) {
	return grade == "first", nil
}

func (g *lifecycleGrades) ValidateVersion(_ context.Context, version int64, grade string) error {
	if version != g.version {
		return command.ErrDictionaryChanged
	}
	if grade != "" && grade != "first" {
		return command.ErrInvalid
	}
	return nil
}

// TestPostgresVersionedWishIdentity 验证受控标签写入、提审复核和旧稿兼容。
func TestPostgresVersionedWishIdentity(t *testing.T) {
	ctx := context.Background()
	f := lifecycleSetup(t)
	s := f.service
	grades := &lifecycleGrades{version: 1}
	s.policy.grades = grades
	in := draftInput()
	in.IdentityMode = "semi"
	in.IdentityDictionaryVersion = pointer(int64(1))
	if _, err := s.Create(ctx, f.token, uuid.NewString(), "no-tags", in); !errors.Is(err, command.ErrInvalid) {
		t.Fatal("半匿名必须有标签", err)
	}
	in.IdentityTags = &IdentityTags{Campus: pointer("any")}
	if _, err := s.Create(ctx, f.token, uuid.NewString(), "any-campus", in); !errors.Is(err, command.ErrInvalid) {
		t.Fatal("身份标签不得选择不限校区", err)
	}
	in.IdentityTags = &IdentityTags{Campus: pointer("wushan")}
	created, err := s.Create(ctx, f.token, uuid.NewString(), "semi-draft", in)
	if err != nil {
		t.Fatal(err)
	}
	grades.version++
	if _, err = s.SubmitForPublication(ctx, f.token, uuid.NewString(), "outdated", created.ID, created.Version, created.ContentVersion); !errors.Is(err, command.ErrDictionaryChanged) {
		t.Fatal("提审接受了已过期的字典版本", err)
	}
	in.IdentityDictionaryVersion = pointer(grades.version)
	updated, err := s.Update(ctx, f.token, uuid.NewString(), "refresh", created.ID, UpdateInput{ContentInput: in, ExpectedVersion: created.Version})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SubmitForPublication(ctx, f.token, uuid.NewString(), "submit-refreshed", updated.ID, updated.Version, updated.ContentVersion); err != nil {
		t.Fatal(err)
	}
	in.IdentityDictionaryVersion, in.IdentityTags = nil, nil
	if _, err = s.Create(ctx, f.token, uuid.NewString(), "legacy-semi", in); err != nil {
		t.Fatal("旧客户端的输入契约发生变化", err)
	}
}

func lifecycleSetup(t *testing.T) *lifecycleFixture {
	t.Helper()
	dsn := testconfig.Value("wish_lifecycle_test_dsn")
	if dsn == "" {
		t.Skip("需隔离PG：按模块要求提供隔离依赖后运行相关集成测试")
	}
	open := func(role string) *gorm.DB {
		t.Helper()
		connection := dsn
		if role != "" {
			connection += " options='-c role=" + role + "'"
		}
		db, e := gorm.Open(postgres.New(postgres.Config{DSN: connection, PreferSimpleProtocol: true}), &gorm.Config{Logger: gormlog.Default.LogMode(gormlog.Silent)})
		if e != nil {
			t.Fatal("连接失败")
		}
		p, _ := db.DB()
		t.Cleanup(func() { p.Close() })
		return db
	}
	root := open("")
	log := zap.NewNop()
	if e := migration.Run(context.Background(), root, log, "up"); e != nil {
		t.Fatal(e)
	}
	if e := testconfig.ApplyDatabaseRoles(context.Background(), root, log); e != nil {
		t.Fatal(e)
	}
	codec, _ := securedata.New(&testKeys{}, log)
	cfg := serviceConfig()
	cfg.Command.Timeout = 15 * time.Second
	s, e := NewService(open("liyuanci_api"), log, codec, nil, cfg)
	if e != nil {
		t.Fatal(e)
	}
	f := &lifecycleFixture{t: t, root: root, service: s, owner: uuid.NewString(), token: uuid.NewString()}
	if e = root.Create(&entity.Account{ID: f.owner, Verification: "verified", Nickname: "合成作者"}).Error; e != nil {
		t.Fatal(e)
	}
	h := sha256.Sum256([]byte(f.token))
	if e = root.Create(&entity.Session{
		ID:        uuid.NewString(),
		AccountID: &f.owner,
		TokenHash: h[:],
		AuthEpoch: 1,
		ExpiresAt: time.Now().Add(time.Hour),
	}).Error; e != nil {
		t.Fatal(e)
	}
	return f
}

func (f *lifecycleFixture) exec(q string, args ...any) {
	f.t.Helper()
	if e := f.root.Exec(q, args...).Error; e != nil {
		f.t.Fatal(e)
	}
}

func (f *lifecycleFixture) create() CreatedDraft {
	f.t.Helper()
	out, e := f.service.Create(context.Background(), f.token, uuid.NewString(), "create", draftInput())
	if e != nil {
		f.t.Fatal(e)
	}
	return out
}

// approve 仅在测试迁移身份中构造审核结果，不实现或冒充真实审核供应商。
func (f *lifecycleFixture) approve(id string, school bool) {
	f.t.Helper()
	a, e := readAggregate(context.Background(), f.root, id, false)
	if e != nil {
		f.t.Fatal(e)
	}
	if a.content.ReviewTaskID == nil {
		f.t.Fatal("未送审")
	}
	f.exec("UPDATE public.moderation_tasks SET status='approved',decision='approved' WHERE id=?", *a.content.ReviewTaskID)
	f.exec(
		"UPDATE public.content_registry SET status='approved',school_detection_state='completed',school_related=?,school_detection_version='synthetic-detector' WHERE id=?",
		school,
		a.registry.ID,
	)
	f.exec(
		"UPDATE public.wish_versions SET moderation_status='approved',school_detection_state='completed',school_related=?,school_detection_version='synthetic-detector',public_body='合成已审正文',identity_tags='{}' WHERE wish_id=? AND content_version=?",
		school,
		id,
		a.content.ContentVersion,
	)
	f.exec("UPDATE public.wishes SET state='ready',version=version+1 WHERE id=?", id)
}

func (f *lifecycleFixture) ready() CreatedDraft {
	f.t.Helper()
	out := f.create()
	out, e := f.service.Submit(
		context.Background(),
		f.token,
		uuid.NewString(),
		"submit",
		out.ID,
		out.Version,
		out.ContentVersion,
	)
	if e != nil {
		f.t.Fatal(e)
	}
	f.approve(out.ID, false)
	out, e = resolveCreated(context.Background(), f.root, out.ID, f.owner)
	if e != nil {
		f.t.Fatal(e)
	}
	return out
}

// TestPostgresLifecycle 追溯 T014/REQ-003/004/005/008/018：编辑/删除/送审与上架均使用真实运行角色和同一根事务。
func TestPostgresLifecycle(t *testing.T) {
	f := lifecycleSetup(t)
	s := f.service
	ctx := context.Background()
	out := f.create()
	if _, e := readAggregate(ctx, s.db, out.ID, false); e != nil {
		t.Fatal("读取聚合失败", e)
	}
	updated, e := s.Update(
		ctx,
		f.token,
		"edit",
		"edit",
		out.ID,
		UpdateInput{
			ContentInput:    ContentInput{Category: "other", Campus: "wushan", Body: "新合成正文", DurationDays: pointer(30)},
			ExpectedVersion: 1,
			RefreshExpiry:   true,
		},
	)
	if e != nil || updated.Version != 2 || updated.ContentVersion != 2 || updated.State != Draft {
		t.Fatal(updated, e)
	}
	if _, e = s.Update(ctx, f.token, "stale", "stale", out.ID, UpdateInput{ContentInput: draftInput(), ExpectedVersion: 1}); !errors.Is(e, command.ErrVersionConflict) {
		t.Fatal(e)
	}
	if replay, e := s.Update(
		ctx,
		f.token,
		"edit",
		"replay",
		out.ID,
		UpdateInput{
			ContentInput:    ContentInput{Category: "other", Campus: "wushan", Body: "新合成正文", DurationDays: pointer(30)},
			ExpectedVersion: 1,
			RefreshExpiry:   true,
		},
	); e != nil || replay != updated {
		t.Fatal(replay, e)
	}
	var old entity.WishVersion
	if e = f.root.Where("wish_id=? AND content_version=1", out.ID).Take(&old).Error; e != nil || old.ModerationStatus != "obsolete" {
		t.Fatal(old, e)
	}
	submitted, e := s.Submit(ctx, f.token, "submit", "submit", out.ID, 2, 2)
	if e != nil || submitted.State != PendingReview || submitted.Version != 3 {
		t.Fatal(submitted, e)
	}
	var submittedVersion entity.WishVersion
	if e = f.root.Where("wish_id=? AND content_version=?", out.ID, submitted.ContentVersion).Take(&submittedVersion).Error; e != nil || submittedVersion.ReviewTaskID == nil {
		t.Fatal("送审版本缺少审核任务", e)
	}
	workOfSubmission := f.root.Where("kind='wish_review' AND target_id=?", *submittedVersion.ReviewTaskID).Session(&gorm.Session{})
	var n int64
	if e = workOfSubmission.Model(&entity.WorkItem{}).Count(&n).Error; e != nil || n != 1 {
		t.Fatal("送审未原子追加工作", n, e)
	}
	if replay, e := s.Submit(ctx, f.token, "submit", "replay", out.ID, 2, 2); e != nil || replay != submitted {
		t.Fatal(replay, e)
	}
	// 密钥失败发生在旧审核作废之后，必须把作废和版本写入一起回滚。
	keys := s.codec
	failedCodec, _ := securedata.New(&testKeys{failed: true}, zap.NewNop())
	s.codec = failedCodec
	if _, e := s.Update(
		ctx,
		f.token,
		"edit-fail",
		"edit",
		out.ID,
		UpdateInput{ContentInput: draftInput(), ExpectedVersion: 3},
	); !errors.Is(e, command.ErrUnavailable) {
		t.Fatal(e)
	}
	s.codec = keys
	var unchanged entity.Wish
	if e := f.root.Where("id=?", out.ID).Take(&unchanged).Error; e != nil || unchanged.Version != 3 {
		t.Fatal("编辑失败未回滚", unchanged, e)
	}
	var pending entity.WorkItem
	if e := workOfSubmission.Take(&pending).Error; e != nil || pending.Status != "pending" {
		t.Fatal("工作取消未回滚", pending, e)
	}
	// 编辑待审内容会取消旧工作，旧task不能成为新版本的审批依据。
	edited, e := s.Update(
		ctx,
		f.token,
		"edit-pending",
		"edit",
		out.ID,
		UpdateInput{ContentInput: draftInput(), ExpectedVersion: 3},
	)
	if e != nil {
		t.Fatal(e)
	}
	var work entity.WorkItem
	if e = workOfSubmission.Take(&work).Error; e != nil || work.Status != "cancelled" {
		t.Fatal(work, e)
	}
	if e = s.Delete(ctx, f.token, "delete", "delete", out.ID, edited.Version); e != nil {
		t.Fatal(e)
	}
	if e = s.Delete(ctx, f.token, "delete", "replay", out.ID, edited.Version); e != nil {
		t.Fatal("删除未幂等", e)
	}
	if _, e = s.Create(ctx, f.token, "new", "new", draftInput()); e != nil {
		t.Fatal(e)
	}
	if _, e = resolveCreated(ctx, f.root, out.ID, f.owner); !errors.Is(e, command.ErrNotFound) {
		t.Fatal("已删除仍可访问", e)
	}
	var versions []entity.WishVersion
	f.root.Where("wish_id=?", out.ID).Find(&versions)
	for _, v := range versions {
		if string(v.BodyCipher) != "{}" {
			t.Fatal("已删除仍有密文")
		}
	}
	// 同一作者四条不同心愿可并发上架，分别从成功公开起计算期限。
	ready := make([]CreatedDraft, 4)
	for i := range ready {
		ready[i] = f.ready()
	}
	var wg sync.WaitGroup
	results := make(chan CreatedDraft, 4)
	failures := make(chan error, 4)
	for _, r := range ready {
		wg.Add(1)
		go func(r CreatedDraft) {
			defer wg.Done()
			v, e := s.Publish(ctx, f.token, uuid.NewString(), "publish", r.ID, r.Version)
			results <- v
			failures <- e
		}(r)
	}
	wg.Wait()
	close(results)
	close(failures)
	for e := range failures {
		if e != nil {
			t.Fatal(e)
		}
	}
	published := []CreatedDraft{}
	for r := range results {
		if r.State == Published {
			published = append(published, r)

		} else {
			t.Fatal(r)
		}
	}
	if len(published) != 4 {
		t.Fatal("published count", len(published))
	}
	waiting := f.ready()
	// 热度相同按发布时间与 ID 排序，关键词和排序变化后拒绝旧游标。
	filter := Query{Sort: "hot", Keyword: "已审正文", Limit: 2}
	first, e := s.List(ctx, "discovery", filter)
	if e != nil || len(first.Items) != 2 || first.NextCursor == nil {
		t.Fatal(first, e)
	}
	filter.Cursor = *first.NextCursor
	second, e := s.List(ctx, "discovery", filter)
	if e != nil || len(second.Items) != 2 || second.NextCursor != nil ||
		second.Items[0].ID == first.Items[0].ID || second.Items[0].ID == first.Items[1].ID {
		t.Fatal(second, e)
	}
	filter.Keyword = "不存在的合成搜索词"
	if _, e := s.List(ctx, "discovery", filter); !errors.Is(e, command.ErrInvalid) {
		t.Fatal("允许跨搜索词使用游标", e)
	}
	t.Run("周榜只计近期有效应愿", func(t *testing.T) {
		applicant, token := uuid.NewString(), uuid.NewString()
		f.exec("INSERT INTO public.accounts(id,nickname,verification) VALUES (?,'合成应愿人','verified')", applicant)
		hash := sha256.Sum256([]byte(token))
		if e := f.root.Create(&entity.Session{ID: uuid.NewString(), AccountID: &applicant,
			TokenHash: hash[:], AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}).Error; e != nil {
			t.Fatal(e)
		}
		target := published[2]
		application, e := s.Apply(ctx, token, uuid.NewString(), "discovery", target.ID,
			ApplicationInput{Message: "合成应愿说明", WishContentVersion: target.ContentVersion})
		if e != nil {
			t.Fatal(e)
		}
		before, e := s.Weekly(ctx, "discovery")
		if e != nil || len(before.Items) != 0 {
			t.Fatal("待审申请参与热度", before, e)
		}
		f.exec("UPDATE public.content_registry SET status='approved' WHERE kind='application' AND entity_id=?", application.ID)
		f.exec("UPDATE public.moderation_tasks SET status='approved',decision='approved' WHERE id=(SELECT review_task_id FROM public.applications WHERE id=?)", application.ID)
		f.exec("UPDATE public.applications SET status='active' WHERE id=?", application.ID)
		weekly, e := s.Weekly(ctx, "discovery")
		if e != nil || len(weekly.Items) != 1 || weekly.Items[0].ID != target.ID {
			t.Fatal("有效应愿未进入周榜", weekly, e)
		}
		f.exec("UPDATE public.applications SET created_at=clock_timestamp()-interval '8 days' WHERE id=?", application.ID)
		weekly, e = s.Weekly(ctx, "discovery")
		if e != nil || len(weekly.Items) != 0 {
			t.Fatal("历史应愿进入周榜", weekly, e)
		}
		total, e := s.List(ctx, "discovery", Query{Sort: "hot", Limit: 1})
		if e != nil || len(total.Items) != 1 || total.Items[0].ID != target.ID {
			t.Fatal("历史应愿未计入累计热度", total, e)
		}
	})
	t.Run("详情打开逐次计入累计和周榜", func(t *testing.T) {
		target := published[0]
		if _, e := s.Detail(ctx, "", "discovery", target.ID); e != nil {
			t.Fatal(e)
		}
		for range 2 {
			if _, e := s.OpenDetail(ctx, "", "discovery", target.ID); e != nil {
				t.Fatal(e)
			}
		}
		var count int64
		if e := f.root.Model(&entity.WishDetailView{}).Where("wish_id=?", target.ID).Count(&count).Error; e != nil || count != 2 {
			t.Fatal("两次打开必须各计一分，普通查询不计分", count, e)
		}
		weekly, e := s.Weekly(ctx, "discovery")
		if e != nil || len(weekly.Items) != 1 || weekly.Items[0].ID != target.ID {
			t.Fatal("详情打开未进入周榜", weekly, e)
		}

		// 老客户端没有页面事件协议，GET继续聚合；新版GET与POST不能双计。
		for _, supported := range []bool{false, true} {
			if _, e = s.OpenDetail(WithIdentityCapability(ctx, supported), "", "view-count", target.ID); e != nil {
				t.Fatal(e)
			}
		}
		eventID := uuid.NewString()
		for range 2 {
			if e = contentquery.RecordView(ctx, s.db, "wish", target.ID, eventID, time.Now()); e != nil {
				t.Fatal(e)
			}
		}
		stats, e := contentquery.ReadStats(ctx, s.db, "wish", []string{target.ID}, "")
		if e != nil || stats[target.ID].ViewCount != 2 {
			t.Fatal("新旧浏览协议或重试导致重复计数", stats, e)
		}
		f.exec("UPDATE public.wish_detail_views SET viewed_at=clock_timestamp()-interval '8 days' WHERE wish_id=?", target.ID)
		weekly, e = s.Weekly(ctx, "discovery")
		if e != nil || len(weekly.Items) != 0 {
			t.Fatal("历史详情打开进入周榜", weekly, e)
		}
		total, e := s.List(ctx, "discovery", Query{Sort: "hot", Limit: 1})
		if e != nil || len(total.Items) != 1 || total.Items[0].ID != target.ID {
			t.Fatal("两次历史详情打开应高于一次有效应愿", total, e)
		}
		// 已授权详情随后遇到下架，旧GET旁路必须等待同一锁并复核，不能继续追加统计。
		tx := f.root.Begin()
		defer tx.Rollback()
		if tx.Error != nil {
			t.Fatal(tx.Error)
		}
		if _, e = command.LockPlan(ctx, tx, command.Discovery{
			Accounts: []string{f.owner}, Resources: []command.Resource{{Kind: command.Wish, ID: target.ID}},
		}, time.Second); e != nil {
			t.Fatal(e)
		}
		started, done := make(chan struct{}), make(chan struct{})
		go func() {
			close(started)
			s.recordWishDetailView(WithIdentityCapability(ctx, false), "view-race", target.ID, target.ContentVersion)
			close(done)
		}()
		<-started
		select {
		case <-done:
			t.Fatal("详情旁路没有遵循父资源锁")
		case <-time.After(100 * time.Millisecond):
		}
		if e = tx.Model(&entity.Wish{}).Where("id=?", target.ID).Update("state", "withdrawn").Error; e != nil {
			t.Fatal(e)
		}
		if e = tx.Commit().Error; e != nil {
			t.Fatal(e)
		}
		<-done
		stats, e = contentquery.ReadStats(ctx, s.db, "wish", []string{target.ID}, "")
		if e != nil || stats[target.ID].ViewCount != 2 {
			t.Fatal("下架提交后旧详情继续累计", stats, e)
		}
		f.exec("UPDATE public.wishes SET state='published' WHERE id=?", target.ID)
	})
	t.Run("心愿支持幂等、排序与周榜", func(t *testing.T) {
		target := published[1].ID
		if _, e := s.SetSupport(ctx, "", "support", target, true); !errors.Is(e, command.ErrUnauthenticated) {
			t.Fatal("游客能够支持", e)
		}
		// 作者可支持自己的心愿，并发重试均应只返回一票。
		var writes sync.WaitGroup
		for range 6 {
			writes.Go(func() {
				state, e := s.SetSupport(ctx, f.token, "support", target, true)
				if e != nil || !state.Supported || state.SupportCount != 1 {
					t.Errorf("重复支持未保持一票：%+v %v", state, e)
				}
			})
		}
		writes.Wait()
		detail, e := s.Detail(ctx, f.token, "support", target)
		if e != nil || detail.Support == nil || !detail.Support.Supported || detail.Support.SupportCount != 1 {
			t.Fatal("作者详情支持状态错误", detail.Support, e)
		}
		query := Query{Sort: SortSupport, ViewerToken: f.token, Limit: 1}
		list, e := s.List(ctx, "support", query)
		if e != nil || len(list.Items) != 1 || list.Items[0].ID != target || !list.Items[0].Supported || list.NextCursor == nil {
			t.Fatal("支持排序或本人状态错误", list, e)
		}
		query.Cursor, query.Limit = *list.NextCursor, 2
		list, e = s.List(ctx, "support", query)
		if e != nil || len(list.Items) != 2 || list.Items[0].ID == target || list.Items[1].ID == target {
			t.Fatal("支持排序游标错误", list, e)
		}
		weekly, e := s.Weekly(ctx, "support")
		if e != nil || len(weekly.Items) != 1 || weekly.Items[0].ID != target || weekly.Items[0].HeatScore != 1 {
			t.Fatal("支持应计入心愿周榜", weekly, e)
		}
		f.exec("UPDATE public.wish_supports SET created_at=clock_timestamp()-interval '8 days' WHERE wish_id=?", target)
		if _, e = s.SetSupport(ctx, f.token, "support", target, true); e != nil {
			t.Fatal(e)
		}
		weekly, e = s.Weekly(ctx, "support")
		if e != nil || len(weekly.Items) != 0 {
			t.Fatal("历史支持或重试不应计入周榜", weekly, e)
		}
		for range 2 {
			state, e := s.SetSupport(ctx, f.token, "support", target, false)
			if e != nil || state.Supported || state.SupportCount != 0 {
				t.Fatal("重复取消应保持零票", state, e)
			}
		}
	})
	var row entity.Wish
	f.root.Where("id=?", waiting.ID).Take(&row)
	if row.ExpiresAt != nil || row.PublishedAt != nil {
		t.Fatal("满额提前计时")
	}
	// 撤下只作废申请，不清除已通过审核；重新编辑后仍需要新审核。
	withdrawn, e := s.Withdraw(ctx, f.token, "withdraw", "withdraw", published[0].ID, published[0].Version)
	if e != nil || withdrawn.State != Withdrawn {
		t.Fatal(withdrawn, e)
	}
	if e = s.Delete(ctx, f.token, "not-draft", "delete", withdrawn.ID, withdrawn.Version); !errors.Is(e, command.ErrConflict) {
		t.Fatal(e)
	}
	waiting, e = s.Publish(ctx, f.token, "publish-again", "publish", waiting.ID, waiting.Version)
	if e != nil || waiting.State != Published {
		t.Fatal(waiting, e)
	}
	// 到期由数据库当前时刻判断，不能重新公开已到期内容。
	r := f.ready()
	f.exec("UPDATE public.wishes SET expires_at=clock_timestamp()-interval '1 second' WHERE id=?", r.ID)
	expired, e := s.Publish(ctx, f.token, "expired", "expired", r.ID, r.Version)
	if e != nil || expired.State != Expired {
		t.Fatal(expired, e)
	}
	// 审核仅有approved字符串不足以公开：旧限制代次和未人工涉校结果都必须失败关闭。
	r = f.ready()
	f.exec("UPDATE public.wishes SET restriction_epoch=restriction_epoch+1 WHERE id=?", r.ID)
	if _, e = s.Publish(ctx, f.token, "old-approval", "publish", r.ID, r.Version); !errors.Is(e, command.ErrConflict) {
		t.Fatal(e)
	}
	r = f.ready()
	a, e := readAggregate(ctx, f.root, r.ID, false)
	if e != nil {
		t.Fatal(e)
	}
	f.exec("UPDATE public.wish_versions SET school_related=true WHERE wish_id=?", r.ID)
	f.exec("UPDATE public.content_registry SET school_related=true WHERE id=?", a.registry.ID)
	if _, e = s.Publish(ctx, f.token, "school", "school", r.ID, r.Version); !errors.Is(e, command.ErrConflict) {
		t.Fatal(e)
	}
	// 运行身份不能把任务改为人工通过或改写审核意见。
	if e = s.db.Exec("UPDATE public.moderation_tasks SET decision='approved' WHERE id=?", *a.content.ReviewTaskID).Error; e == nil {
		t.Fatal("学生运行角色能写审核结论")
	}

	// 编辑已上架心愿原子作废旧申请及其工作源。
	applicant := uuid.NewString()
	if e := f.root.Create(&entity.Account{ID: applicant, Nickname: "合成应愿人"}).Error; e != nil {
		t.Fatal(e)
	}
	appID := uuid.NewString()
	if e := f.root.Create(&entity.Application{
		ID:                 appID,
		WishID:             published[1].ID,
		WishContentVersion: 1,
		ApplicantID:        applicant,
		Status:             "active",
		MessageCipher:      []byte(`{}`),
	}).Error; e != nil {
		t.Fatal(e)
	}
	workID := uuid.NewString()
	if e := f.root.Create(&entity.WorkItem{
		ID:          workID,
		Kind:        "application_scan",
		TargetKind:  "application",
		TargetID:    appID,
		OperationID: uuid.NewString(),
	}).Error; e != nil {
		t.Fatal(e)
	}
	if _, e := s.Update(
		ctx,
		f.token,
		"published-edit",
		"edit",
		published[1].ID,
		UpdateInput{ContentInput: draftInput(), ExpectedVersion: published[1].Version},
	); e != nil {
		t.Fatal(e)
	}
	var app entity.Application
	if e := f.root.Where("id=?", appID).Take(&app).Error; e != nil || app.Status != "invalidated" || app.Version != 2 {
		t.Fatal(app, e)
	}
	var cancelled entity.WorkItem
	if e := f.root.Where("id=?", workID).Take(&cancelled).Error; e != nil || cancelled.Status != "cancelled" {
		t.Fatal(cancelled, e)
	}

	// 应愿中跨原期限继续履约，同时不限制其他心愿上架。
	g := lifecycleSetup(t)
	matching := g.ready()
	g.exec("UPDATE public.wishes SET state='matching',published_at=clock_timestamp()-interval '8 days',expires_at=clock_timestamp()-interval '1 day' WHERE id=?", matching.ID)
	for range 2 {
		candidate := g.ready()
		v, e := g.service.Publish(ctx, g.token, uuid.NewString(), "matching-quota", candidate.ID, candidate.Version)
		if e != nil || v.State != Published {
			t.Fatal(v, e)
		}
	}
	candidate := g.ready()
	v, e := g.service.Publish(ctx, g.token, uuid.NewString(), "matching-quota-full", candidate.ID, candidate.Version)
	if e != nil || v.State != Published {
		t.Fatal("应愿中的心愿仍限制新上架", v, e)
	}

	// 授权查询失败必须映射依赖故障，不能因错误被折叠成“不存在”而误报404。
	injected := false
	callback := "synthetic_wish_authorize_failure"
	if e := s.db.Callback().Query().Before("gorm:query").Register(callback, func(db *gorm.DB) {
		if !strings.HasSuffix(db.Statement.Table, "wishes") {
			return
		}
		where, ok := db.Statement.Clauses["WHERE"].Expression.(clause.Where)
		if !ok {
			return
		}
		for _, expression := range where.Exprs {
			if raw, ok := expression.(clause.Expr); ok && strings.Contains(raw.SQL, "owner_id") {
				injected = true
				db.AddError(gorm.ErrInvalidDB)
			}
		}
	}); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.db.Callback().Query().Remove(callback) })
	if _, e := s.Update(
		ctx,
		f.token,
		uuid.NewString(),
		"authorize-failure",
		candidate.ID,
		UpdateInput{ContentInput: draftInput(), ExpectedVersion: candidate.Version},
	); !injected || !errors.Is(e, command.ErrUnavailable) {
		t.Fatal("授权故障映射错误", injected, e)
	}

}
