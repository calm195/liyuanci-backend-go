package wish

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/modules/chat"
	"github.com/calm195/liyuanci-backend-go/internal/modules/contentinteraction"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
)

// TestTaskBoxPhases 验证时间边界、暂停及停收后的开盒规则。
func TestTaskBoxPhases(t *testing.T) {
	start := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	for _, tc := range []struct {
		now              time.Time
		enabled, started bool
		want             string
	}{
		{start.Add(-time.Nanosecond), true, false, "scheduled"},
		{start, true, false, "collecting"},
		{end.Add(-time.Nanosecond), false, true, "paused"},
		{end, true, false, "open"},
		{end, false, true, "closed"},
		{end, false, false, "draft"},
	} {
		if got := TaskBoxPhase(entity.TaskBoxEvent{StartsAt: start, OpensAt: end, Enabled: tc.enabled, Started: tc.started}, tc.now); got != tc.want {
			t.Errorf("期次阶段 %s，预期 %s", got, tc.want)
		}
	}
}

// TestPostgresTaskBoxWishLifecycle 使用临时数据库，核对永久心愿、旧包、停收和普通评论边界。
func TestPostgresTaskBoxWishLifecycle(t *testing.T) {
	f := lifecycleSetup(t)
	ctx := WithTaskBoxCapability(context.Background(), true)
	s := f.service
	id := uuid.NewString()
	f.exec(`INSERT INTO public.task_box_events(id,name,description,starts_at,opens_at,enabled,started,category,tag,kinds)
		VALUES(?,'合成测试','合成说明',clock_timestamp()-interval '1 day',clock_timestamp()+interval '1 day',true,true,'活动分类','#冬日','["运动"]')`, id)
	in := draftInput()
	in.Category = taskBoxCategory
	in.TaskBoxEventID = id
	in.ExpectedTaskBoxEventVersion = 1
	in.Topics = []string{"#冬日", "#运动"}
	if _, e := s.Create(context.Background(), f.token, uuid.NewString(), "old", in); !errors.Is(e, command.ErrClientUpgradeRequired) {
		t.Fatal("旧端误建任务盒", e)
	}
	in.DurationDays = pointer(7)
	if _, e := s.Create(ctx, f.token, uuid.NewString(), "expires", in); !errors.Is(e, command.ErrInvalid) {
		t.Fatal("任务盒不接收天数", e)
	}
	in.DurationDays = nil
	created, e := s.Create(ctx, f.token, uuid.NewString(), "create", in)
	if e != nil {
		t.Fatal("创建失败", e)
	}
	detail, e := s.Detail(ctx, f.token, "check", created.ID)
	if e != nil || detail.OwnContent == nil || detail.OwnContent.DurationDays != nil || !slices.Contains(detail.OwnContent.Topics, "#冬日") {
		t.Fatal("缺少活动标签或仍有天数", e)
	}
	edit := UpdateInput{ContentInput: in, ExpectedVersion: created.Version}
	edit.Topics = nil
	updated, err := s.Update(ctx, f.token, uuid.NewString(), "retain", created.ID, edit)
	if err != nil {
		t.Fatal("仅更新题面失败", err)
	}
	kept, err := s.Detail(ctx, f.token, "retained", created.ID)
	if err != nil || kept.OwnContent == nil || !slices.Equal(kept.OwnContent.Topics, []string{"#冬日", "#运动"}) {
		t.Fatal("省略话题导致锁定标签或自填话题丢失", err)
	}
	edit.ExpectedVersion = updated.Version
	edit.Topics = []string{}
	created, e = s.Update(ctx, f.token, uuid.NewString(), "edit", created.ID, edit)
	if e != nil {
		t.Fatal(e)
	}
	cleared, e := s.Detail(ctx, f.token, "cleared", created.ID)
	if e != nil || cleared.OwnContent == nil || !slices.Equal(cleared.OwnContent.Topics, []string{"#冬日"}) {
		t.Fatal("清空话题未保留默认标签", e)
	}
	if _, e = s.SubmitForPublication(ctx, f.token, uuid.NewString(), "submit", created.ID, created.Version, created.ContentVersion); e != nil {
		t.Fatal(e)
	}
	f.approve(created.ID, false)
	// 停收后重新开启，即便审过也必须由本人再次确认。
	f.exec("UPDATE public.task_box_events SET epoch=epoch+2,version=version+2 WHERE id=?", id)
	if e = f.root.Transaction(func(db *gorm.DB) error {
		state, err := ApplyApprovedPublication(ctx, db, created.ID, created.ContentVersion)
		if state != Ready || err != nil {
			t.Fatal("停止收集后意外发布", state, err)
		}
		return err
	}); e != nil {
		t.Fatal(e)
	}
	detail, e = s.Detail(ctx, f.token, "confirmed", created.ID)
	if e != nil || !slices.Contains(detail.AllowedActions, "postWishesIdPublish") || !slices.Contains(detail.OwnContent.Topics, "#冬日") {
		t.Fatal("恢复收集后本人无法确认", e)
	}
	posted, e := s.Publish(ctx, f.token, uuid.NewString(), "publish", created.ID, detail.Version)
	if e != nil {
		t.Fatal("本人确认发布", e)
	}
	if _, e = s.Detail(context.Background(), "", "legacy", posted.ID); !errors.Is(e, command.ErrClientUpgradeRequired) {
		t.Fatal("旧包直达", e)
	}
	if _, e = s.SetComments(ctx, f.token, uuid.NewString(), "disable", posted.ID, posted.Version, false); !errors.Is(e, command.ErrConflict) {
		t.Fatal("封存期意外关评", e)
	}
	detail, e = s.Detail(ctx, "", "public", posted.ID)
	if e != nil || detail.TaskBoxPhase != "collecting" || detail.CommentsOpen || detail.TaskBoxTag != "#冬日" || detail.ExpiresAt != nil {
		t.Fatal("封存期展示错误", e)
	}
	comment := CommentInput{Kind: "author_supplement", Body: "合成补充", ExpectedPostVersion: posted.Version, ExpectedCommentsEpoch: detail.CommentsEpoch}
	if _, e = s.SaveComment(ctx, f.token, uuid.NewString(), "premature", posted.ID, "", comment); !errors.Is(e, command.ErrConflict) {
		t.Fatal("封存期意外创建补充", e)
	}
	edit.ExpectedVersion = posted.Version
	if _, e = s.Update(ctx, f.token, uuid.NewString(), "rewrite", posted.ID, edit); !errors.Is(e, command.ErrConflict) {
		t.Fatal("发布后题面可变", e)
	}
	link, e := s.CreateShare(ctx, f.token, uuid.NewString(), "share", ShareInput{TargetKind: "wish", ID: posted.ID})
	if e != nil {
		t.Fatal("任务盒分享失败", e)
	}
	if target, e := s.ResolveShare(ctx, "", "shared", link.Ref); e != nil || target.Target.TaskBoxEventID != id {
		t.Fatal("任务盒分享缺少期次", e)
	}
	if _, e := s.ResolveShare(context.Background(), "", "old-shared", link.Ref); !errors.Is(e, command.ErrClientUpgradeRequired) {
		t.Fatal("旧包可读任务盒分享", e)
	}
	testTaskBoxNotices(t, ctx, f, id, posted.ID)
	testTaskBoxPublicRoutes(t, ctx, f, id, posted.ID)
	f.exec("UPDATE public.wishes SET published_at=now()-interval '369 days',first_published_at=now()-interval '369 days' WHERE id=?", posted.ID)
	page, e := s.List(ctx, "list", Query{Limit: 20, TaskBoxEventID: id})
	if e != nil || len(page.Items) != 1 || page.Items[0].ID != posted.ID || !page.Items[0].CommentsOpen || page.Items[0].TaskBoxPhase != "closed" {
		t.Fatal("跨年公开失败", e)
	}
	if _, e = s.SaveComment(ctx, f.token, uuid.NewString(), "supplement", posted.ID, "", comment); e != nil {
		t.Fatal("开盒后无法创建补充", e)
	}
	if _, e = s.Withdraw(ctx, f.token, uuid.NewString(), "withdraw", posted.ID, posted.Version); e != nil {
		t.Fatal("撤下失败", e)
	}
	if _, e := s.ResolveShare(ctx, "", "hidden-sharing", link.Ref); !errors.Is(e, command.ErrNotFound) {
		t.Fatal("撤下后分享仍有效", e)
	}
	if _, e = s.Detail(ctx, "", "withdrawn", posted.ID); !errors.Is(e, command.ErrNotFound) {
		t.Fatal("撤下后仍公开", e)
	}
}

// testTaskBoxNotices 验证开盒时刻、旧端、去重、已读与失权。使用工作进程身份运行到期扫描。
func testTaskBoxNotices(t *testing.T, ctx context.Context, f *lifecycleFixture, event, wishID string) {
	t.Helper()
	s := f.service
	notices, err := chat.New(s.db, zap.NewNop(), s.codec, chat.Config{Key: s.receiptKey, Command: s.config.Command, MaxBodyBytes: 2048})
	if err != nil {
		t.Fatal(err)
	}
	sender, entry := uuid.NewString(), uuid.NewString()
	if e := f.root.Create(&entity.Account{ID: sender, Verification: "verified", Nickname: "合成投递者"}).Error; e != nil {
		t.Fatal(e)
	}
	senderToken := uuid.NewString()
	hash := sha256.Sum256([]byte(senderToken))
	if e := f.root.Create(&entity.Session{ID: uuid.NewString(), AccountID: &sender, TokenHash: hash[:], AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}).Error; e != nil {
		t.Fatal(e)
	}
	detail, err := s.Detail(ctx, senderToken, "reader", wishID)
	if err != nil || slices.Contains(detail.AllowedActions, "postWishesIdApplications") {
		t.Fatal("任务盒仍出现应愿入口", err)
	}
	for _, request := range []context.Context{ctx, context.Background()} {
		if _, e := s.Apply(request, senderToken, uuid.NewString(), "apply", wishID, ApplicationInput{Message: "不能应愿", WishContentVersion: detail.ContentVersion}); !errors.Is(e, command.ErrForbidden) {
			t.Fatal("绕过任务盒门禁应愿", e)
		}
	}
	var applies int64
	if e := f.root.Model(&entity.Application{}).Where("wish_id=?", wishID).Count(&applies).Error; e != nil || applies != 0 {
		t.Fatal("产生意外应愿", e)
	}
	create := func(id, kind, text string, parent *string, minutes int) {
		data, e := s.encryptCommentField(ctx, "task_box_"+kind, id, 1, boxPayload{Body: text})
		if e != nil {
			t.Fatal(e)
		}
		at := time.Now().Add(-time.Duration(minutes) * time.Minute)
		row := boxRow{ID: id, WishID: wishID, AuthorID: sender, ParentID: parent, ParentVersion: 1, Type: kind, Kind: "运动", Status: "approved", Screening: "clear", Version: 1, Revision: 1, CreatedAt: at, VisibleFrom: &at, Payload: data}
		if parent == nil {
			row.Receipt = &id
		}
		if e = f.root.Create(&row).Error; e != nil {
			t.Fatal(e)
		}
	}
	create(entry, "task", "合成任务", nil, 60)
	reply := uuid.NewString()
	create(reply, "reply", "合成回复", &entry, 30)
	histories, err := resourceplaza.New(s.db, zap.NewNop(), s.codec, resourceplaza.Config{Command: s.config.Command, Key: s.receiptKey, TaskBoxHistory: s.PublishedTaskBoxHistory})
	if err != nil {
		t.Fatal(err)
	}
	type page struct {
		Items []resourceplaza.HistoryItem `json:"items"`
		Next  string                      `json:"next_cursor"`
	}
	read := func(c context.Context, cursor string) page {
		t.Helper()
		readers := map[string]resourceplaza.HistoryProjector{"wish": func(context.Context, *gorm.DB, resourceplaza.HistoryViewer, string) (resourceplaza.HistoryItem, error) {
			return resourceplaza.HistoryItem{}, errors.New("普通评论入口不能读取任务")
		}}
		v, e := histories.CommentHistory(c, senderToken, "history", resourceplaza.Query{Scope: "wish", Limit: 1, Cursor: cursor}, readers)
		if e != nil {
			t.Fatal("任务评论历史错误", e)
		}
		data, e := json.Marshal(v)
		var out page
		if e != nil || json.Unmarshal(data, &out) != nil {
			t.Fatal("评论历史投影解析失败", e)
		}
		return out
	}
	if v, e := s.Detail(ctx, f.token, "sealed", wishID); e != nil || v.CommentCount != 0 {
		t.Fatal("封存期间泄露评论数量", e)
	}
	if len(read(ctx, "").Items) != 0 {
		t.Fatal("封存期普通评论历史泄露任务")
	}
	scan := func() {
		t.Helper()
		if e := f.root.Transaction(func(db *gorm.DB) error {
			if e := db.Exec("SET LOCAL ROLE liyuanci_domain_worker").Error; e != nil {
				return e
			}
			_, e := (chat.TaskBoxNoticeWorker{DB: db}).ProcessNext(ctx)
			return e
		}); e != nil {
			t.Fatal("开盒提醒扫描失败", e)
		}
	}
	unread := func(c context.Context) int64 {
		t.Helper()
		stats, e := notices.NotificationSummary(c, f.token, "count")
		if e != nil {
			t.Fatal("未读统计失败", e)
		}
		return stats.UnreadCount
	}
	list := func(c context.Context) []chat.Notification {
		t.Helper()
		p, e := notices.Notifications(c, f.token, "list", chat.Query{Limit: 20})
		if e != nil {
			t.Fatal("通知列表失败", e)
		}
		return p.Items
	}
	expectSent := func(n int64) {
		t.Helper()
		var count int64
		if e := f.root.Model(&entity.Notification{}).Where("type='task_box_opened' AND target_ref=?", entry).Count(&count).Error; e != nil || count != n {
			t.Fatal("开盒提醒数量错误", e, count)
		}
	}
	scan()
	expectSent(0)
	before := unread(ctx)
	f.exec("UPDATE public.task_box_events SET enabled=false, starts_at=now()-interval '370 days',opens_at=now()-interval '366 days' WHERE id=?", event)
	f.exec("UPDATE public.task_box_entries SET screening='isolated' WHERE id=?", entry)
	scan()
	expectSent(0)
	if len(read(ctx, "").Items) != 0 {
		t.Fatal("隔离任务或回复从历史泄露")
	}
	f.exec("UPDATE public.task_box_entries SET screening='clear' WHERE id=?", entry)
	if v, e := s.Detail(ctx, f.token, "opened", wishID); e != nil || v.CommentCount != 2 {
		t.Fatal("开盒后评论数量不正确", v.CommentCount, e)
	}
	if len(read(context.Background(), "").Items) != 0 {
		t.Fatal("旧包读到任务历史")
	}
	first := read(ctx, "")
	if len(first.Items) != 1 || first.Items[0].ID != reply || first.Items[0].Body != "合成回复" || first.Next == "" {
		t.Fatal("本人公开回复未正确入页")
	}
	second := read(ctx, first.Next)
	if len(second.Items) != 1 || second.Items[0].ID != entry || second.Items[0].Body != "合成任务" || second.Next != "" {
		t.Fatal("本人任务未按游标继续翻页")
	}
	for _, item := range []resourceplaza.HistoryItem{first.Items[0], second.Items[0]} {
		if item.Target == nil || item.Target.TaskBoxEntryID != entry || item.Target.ID != wishID || !slices.Equal(item.AllowedActions, []string{"locate"}) {
			t.Fatal("任务历史不能定位或混入了普通评论动作")
		}
	}
	f.exec("UPDATE public.task_box_entries SET status='withdrawn' WHERE id=?", entry)
	if p := read(ctx, ""); len(p.Items) != 1 || p.Items[0].ID != reply || p.Next != "" {
		t.Fatal("撤回楼占位丢失回复或泄露正文")
	}
	f.exec("UPDATE public.task_box_entries SET status='approved' WHERE id=?", entry)
	scan()
	scan()
	expectSent(1)
	if unread(ctx) != before+1 || unread(context.Background()) != 0 || len(list(context.Background())) != 0 {
		t.Fatal("开盒提醒新旧端计数不符")
	}
	items := list(ctx)
	if len(items) == 0 {
		t.Fatal("缺少开盒提醒")
	}
	n := items[0]
	if n.Kind != "task_box_opened" || n.TaskBoxEntryID == nil || *n.TaskBoxEntryID != entry || n.TargetRef == nil || *n.TargetRef != wishID {
		t.Fatal("开盒提醒目标不符")
	}
	f.exec("UPDATE public.task_box_entries SET status='removed' WHERE id=?", entry)
	if unread(ctx) != before || len(list(ctx)) != len(items)-1 || len(read(ctx, "").Items) != 0 {
		t.Fatal("已移除任务仍显示提醒")
	}
	if _, e := notices.ReadNotification(ctx, f.token, uuid.NewString(), "removed", n.ID, n.Version); !errors.Is(e, command.ErrNotFound) {
		t.Fatal("已移除提醒仍可操作", e)
	}
	f.exec("UPDATE public.task_box_entries SET status='approved',notified_at=NULL WHERE id=?", entry)
	scan()
	expectSent(1)
	if _, e := notices.ReadNotification(context.Background(), f.token, uuid.NewString(), "legacy", n.ID, n.Version); !errors.Is(e, command.ErrNotFound) {
		t.Fatal("旧端仍可操作提醒", e)
	}
	if _, e := notices.ReadNotification(ctx, f.token, uuid.NewString(), "read", n.ID, n.Version); e != nil || unread(ctx) != before {
		t.Fatal("已读失败", e)
	}
}

// TestTaskBoxPausedCommands 使用空数据库依赖，确认暂停会先于密文、预约和回执处理生效。
func TestTaskBoxPausedCommands(t *testing.T) {
	s := &Service{}
	base := WithTaskBoxCapability(context.Background(), true)
	ctx := command.WithTaskBoxPauses(base, command.TaskBoxPauses{PauseWrites: true})
	for _, op := range []string{"task", "feedback", "edit", "image", "reply"} {
		if _, err := s.BoxWrite(ctx, BoxRequest{Op: op}, BoxInput{}); !errors.Is(err, command.ErrUnavailable) {
			t.Fatalf("%s 暂停失效 %v", op, err)
		}
	}
	if err := s.CheckBoxImage(ctx, "", ""); !errors.Is(err, command.ErrUnavailable) {
		t.Fatal("直传预约未隔离", err)
	}
	eventID := uuid.NewString()
	if err := taskBoxDiscussionAllowed(ctx, nil, entity.Wish{TaskBoxEventID: &eventID}); !errors.Is(err, command.ErrUnavailable) {
		t.Fatal("任务盒讨论写入未暂停", err)
	}
	if err := taskBoxDiscussionAllowed(ctx, nil, entity.Wish{}); err != nil {
		t.Fatal("普通心愿误暂停", err)
	}
	hidden := WithTaskBoxCapability(command.WithTaskBoxPauses(base, command.TaskBoxPauses{PauseReads: true}), true)
	if TaskBoxSupported(hidden) {
		t.Fatal("版本头越过读取暂停")
	}
	if _, err := s.BoxRead(hidden, BoxRequest{Op: "photo"}); !errors.Is(err, command.ErrUnavailable) {
		t.Fatal("图片读取未暂停", err)
	}
	resumed := command.WithTaskBoxPauses(hidden, command.TaskBoxPauses{})
	if !TaskBoxSupported(resumed) || command.TaskBoxWritesPaused(resumed, "task") {
		t.Fatal("未解除暂停")
	}
}

// testTaskBoxPublicRoutes 对照同标签的普通心愿和任务盒，检查混合列表、旧包和停读时的内容范围。
func testTaskBoxPublicRoutes(t *testing.T, ctx context.Context, f *lifecycleFixture, event, wishID string) {
	t.Helper()
	s := f.service
	ready := f.ready()
	other, err := s.Publish(ctx, f.token, uuid.NewString(), "regular", ready.ID, ready.Version)
	if err != nil {
		t.Fatal("普通心愿上架失败", err)
	}
	f.exec(`UPDATE public.wish_versions SET public_title='合成广场检索',public_topics='["#冬日"]' WHERE wish_id IN ? AND moderation_status='approved'`, []string{other.ID, wishID})
	newer, err := s.List(ctx, "event", Query{TaskBoxEventID: event, Limit: 2, Keyword: "合成广场检索"})
	if err != nil || len(newer.Items) != 1 || newer.Items[0].ID != wishID || newer.Items[0].CommentCount != 2 {
		t.Fatal("期次检索错误", err)
	}
	f.exec("UPDATE public.wishes SET published_at=now(),first_published_at=now() WHERE id=?", wishID)
	legacy := context.Background()
	paused := command.WithTaskBoxPauses(ctx, command.TaskBoxPauses{PauseReads: true})
	for _, c := range []context.Context{legacy, paused} {
		p, e := s.List(c, "filtered", Query{Limit: 1, Keyword: "合成广场检索"})
		if e != nil || len(p.Items) != 1 || p.Items[0].ID != other.ID || p.NextCursor != nil {
			t.Fatal("旧包或停读后的混合页未补齐普通心愿", e)
		}
	}
	card, err := s.ReadPlazaCard(ctx, f.token, "card", wishID)
	if err != nil || card.TaskBoxEventID != event || card.Public.CommentCount != 2 {
		t.Fatal("广场单卡错漏", err)
	}
	favorites, err := contentinteraction.New(s.db, zap.NewNop(), s.config.Command, s.receiptKey,
		func(c context.Context, token, rid, kind, id string) (contentinteraction.Target, error) {
			item, err := s.PublicInteractionContent(c, token, rid, id)
			return contentinteraction.Target{Title: item.Title}, err
		},
		func(c context.Context, db *gorm.DB, now time.Time, actor, kind, id string) (contentinteraction.Target, error) {
			item, err := s.ReadInteractionContent(c, db, now, id)
			return contentinteraction.Target{Title: item.Title}, err
		})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{other.ID, wishID} {
		if _, e := favorites.SetFavorite(ctx, f.token, uuid.NewString(), "add", "wish", id, true); e != nil {
			t.Fatal("心愿收藏失败", e)
		}
	}
	for _, tc := range []struct {
		c     context.Context
		total int
	}{{legacy, 1}, {paused, 1}, {ctx, 2}} {
		profile, e := s.PublicProfile(tc.c, "", "profile", f.owner, "", 10)
		if e != nil || len(profile.Items) != tc.total {
			t.Fatal("公开主页范围错误", len(profile.Items), e)
		}
		mine, e := s.Own(tc.c, f.token, "list", Query{State: Published, Limit: 10})
		if e != nil || len(mine.Items) != tc.total {
			t.Fatal("个人心愿范围错误", len(mine.Items), e)
		}
		fav, e := favorites.Favorites(tc.c, f.token, "star", "wish", "", 10)
		if e != nil || len(fav.Items) != tc.total {
			t.Fatal("收藏列表范围错误", len(fav.Items), e)
		}
		tags, e := s.Hashtags(tc.c, "", "tags", "#冬日", "", 10, nil)
		if e != nil || len(tags.Items) != tc.total {
			t.Fatal("同标签跨内容展示错误", len(tags.Items), e)
		}
		if tc.total == 2 && tags.Items[0].TaskBoxEventID != event {
			t.Fatal("话题入口缺少期次")
		}
	}
}
