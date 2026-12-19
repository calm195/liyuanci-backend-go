package app

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/contentinteraction"
	"github.com/calm195/liyuanci-backend-go/internal/modules/guide"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
	"github.com/calm195/liyuanci-backend-go/internal/testconfig"
)

// TestPostgresCommunityGuideInteractions 校验共享算法、权限、跨页定位和写入竞态。
func TestPostgresCommunityGuideInteractions(t *testing.T) {
	dsn := testconfig.Value("whisper_text_test_dsn")
	if dsn == "" {
		t.Skip("需隔离 PostgreSQL，由 make integration 启用")
	}
	db, _, _ := applicationDatabase(t, dsn)
	ctx, log := context.Background(), zap.NewNop()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	expect := func(err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Fatalf("错误 %v，预期 %v", err, want)
		}
	}
	cfg := command.Config{Timeout: 10 * time.Second, LockTimeout: 3 * time.Second, ReceiptTTL: time.Hour, MaxAttempts: 3}
	tokens := map[string]string{}
	createActor := func(role, label string, permissions []byte) (id, token string) {
		t.Helper()
		id, token = uuid.NewString(), uuid.NewString()
		hash := sha256.Sum256([]byte(token))
		session := entity.Session{ID: uuid.NewString(), TokenHash: hash[:], AuthEpoch: 1, ExpiresAt: time.Now().Add(time.Hour)}
		if role == "" && permissions == nil {
			must(db.Create(&entity.Account{ID: id, Nickname: label, Verification: "unverified"}).Error)
			session.AccountID = &id
			tokens[token] = id
		} else {
			credential := "community-test-" + id
			must(db.Create(&entity.AdminAccount{ID: id, LoginName: &credential, PasswordHash: &credential, CommunityPermissions: permissions}).Error)
			if role != "" {
				must(db.Create(&entity.AdminRoleBinding{AdminID: id, Role: role}).Error)
			}
			session.AdminID = &id
		}
		must(db.Create(&session).Error)
		return id, token
	}
	owner, _ := createActor("", "同名账号", nil)
	actor, student := createActor("", "同名账号", nil)
	_, another := createActor("", "其他读者", nil)
	_, reviewer := createActor("review_operator", "", nil)
	_, moderator := createActor("crisis_operator", "", nil)
	curatorID, curator := createActor("", "", []byte(`["guide_recommendations"]`))
	cursorKey := bytes.Repeat([]byte{61}, 32)
	service, err := guide.New(db, log, cfg, cursorKey, func(_ context.Context, token, _ string) (string, error) {
		if id, ok := tokens[token]; ok {
			return id, nil
		}
		return "", command.ErrUnauthenticated
	}, nil, nil, nil, false)
	must(err)
	published := func(owner string, when time.Time) string {
		id, attempt := uuid.NewString(), uuid.NewString()
		row := entity.CommunityGuide{
			ID: id, OwnerID: owner, Version: 1, Title: "作者草稿", Body: "作者草稿正文", Category: "life", Status: "published",
			ImageIDs: []string{}, UpdatedAt: when,
			PublicAttempt: &attempt, FirstPublishedAt: &when, RecommendationVersion: 1,
		}
		must(db.Create(&row).Error)
		snapshot := entity.CommunityGuideAttempt{
			ID: attempt, GuideID: id, Revision: 1, Version: 1, Title: "已审标题", Body: "## 已审**正文**\n\n  保留空白",
			Category: "life", Status: "approved", SubmittedAt: when, ImageIDs: []string{},
		}
		must(db.Create(&snapshot).Error)
		return id
	}
	now := time.Now().Add(-time.Minute)
	guideID := published(owner, now.Add(-time.Hour))
	second := published(owner, now.Add(-2*time.Hour))
	third := published(owner, now)
	t.Run("校园攻略仅匹配已审标题且游标绑定查询", func(t *testing.T) {
		router := httpapi.New(log, nil)
		httpapi.RegisterGuides(router, service)
		list := func(values url.Values, want int) (page guide.Page[guide.PublicGuide]) {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/guides?"+values.Encode(), nil)
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			if res.Code != want {
				t.Fatalf("攻略查询返回 %d，预期 %d：%s", res.Code, want, res.Body)
			}
			if want == http.StatusOK {
				var reply struct{ Data guide.Page[guide.PublicGuide] }
				if err := json.Unmarshal(res.Body.Bytes(), &reply); err != nil {
					t.Fatal(err)
				}
				page = reply.Data
			}
			return page
		}
		params := url.Values{"category": {"life"}, "keyword": {"　已审标　"}, "limit": {"1"}}
		one := list(params, http.StatusOK)
		if len(one.Items) != 1 || one.Items[0].ID != third || one.NextCursor == "" {
			t.Fatal("标题匹配的第一页排序或游标错误", one)
		}
		params.Set("cursor", one.NextCursor)
		two := list(params, http.StatusOK)
		if len(two.Items) != 1 || two.Items[0].ID != guideID {
			t.Fatal("标题匹配的后续页错误", two)
		}
		params.Set("keyword", "标题")
		list(params, http.StatusBadRequest)
		params.Del("cursor")
		for _, term := range []string{"作者草稿", "保留空白", "%"} {
			params.Set("keyword", term)
			if page := list(params, http.StatusOK); len(page.Items) != 0 {
				t.Fatal("标题搜索误匹配草稿、正文或通配符", term, page)
			}
		}
		params.Add("keyword", "其他条件")
		list(params, http.StatusBadRequest)
	})
	score := func(want int64) {
		t.Helper()
		metrics, err := service.Metrics(ctx, nil, guideID, actor)
		must(err)
		if metrics.TotalHeat != want {
			t.Fatalf("热度 %+v，预期总分 %d", metrics, want)
		}
	}
	_, err = service.ListRecommendations(ctx, reviewer, "", 20)
	expect(err, command.ErrForbidden)
	recommend := true
	two := make(chan error, 2)
	likeKey := uuid.NewString()
	go func() {
		_, err := service.SetLike(ctx, student, likeKey, "", guideID, true)
		two <- err
	}()
	go func() {
		_, err := service.SetRecommendation(ctx, curator, "recommend", "", guideID, guide.RecommendationInput{
			Recommended: &recommend, ExpectedVersion: 1,
		})
		two <- err
	}()
	must(<-two)
	must(<-two)
	score(101)
	_, err = service.SetRecommendation(ctx, curator, "recommend", "", guideID, guide.RecommendationInput{
		Recommended: &recommend, ExpectedVersion: 1,
	})
	must(err)
	score(101)
	resolve := func(ctx context.Context, _ string, _ string, _ string, id string) (contentinteraction.Target, error) {
		title, summary, err := guide.ReadInteractionSummary(ctx, db, id)
		return contentinteraction.Target{Title: title, Excerpt: summary}, err
	}
	resolveTx := func(ctx context.Context, tx *gorm.DB, _ time.Time, _ string, _ string, id string) (contentinteraction.Target, error) {
		title, summary, err := guide.ReadInteractionSummary(ctx, tx, id)
		return contentinteraction.Target{Title: title, Excerpt: summary}, err
	}
	favorites, err := contentinteraction.New(db, log, cfg, bytes.Repeat([]byte{63}, 32), resolve, resolveTx)
	must(err)
	_, err = favorites.SetFavorite(ctx, student, "favorite", "", "guide", guideID, true)
	must(err)
	score(102)
	t.Run("点赞与收藏按操作人投影并可原键核实", func(t *testing.T) {
		for _, token := range []string{student, another, ""} {
			projection, e := service.PublicGuide(ctx, token, "", guideID)
			if e != nil || projection.Liked != (token == student) || projection.Favorited != (token == student) ||
				projection.LikeCount != 1 || projection.FavoriteCount != 1 {
				t.Fatalf("读者互动投影异常：%+v，错误 %v", projection.Metrics, e)
			}
		}
		liked, e := service.SetLike(ctx, student, likeKey, "", guideID, true)
		if e != nil || !liked.Liked || liked.LikeCount != 1 || liked.TotalHeat != 102 {
			t.Fatalf("原键核实点赞重复计分或回执异常：%+v，错误 %v", liked, e)
		}
		saved, e := favorites.SetFavorite(ctx, student, "favorite", "", "guide", guideID, true)
		if e != nil || !saved.Favorited || saved.TargetID != guideID {
			t.Fatalf("原键核实收藏回执异常：%+v，错误 %v", saved, e)
		}
		var likes, saves int64
		must(db.Model(&entity.CommunityGuideLike{}).Where("guide_id=?", guideID).Count(&likes).Error)
		must(db.Model(&entity.ContentFavorite{}).Where("target_kind=? AND target_id=?", "guide", guideID).Count(&saves).Error)
		if likes != 1 || saves != 1 {
			t.Fatalf("原键核实重复写入：点赞 %d，收藏 %d", likes, saves)
		}
	})
	legacy, err := favorites.Favorites(ctx, student, "", "", "", 20)
	must(err)
	own, err := favorites.Favorites(ctx, student, "", "guide", "", 20)
	must(err)
	if len(legacy.Items) != 0 || len(own.Items) != 1 || own.Items[0].Content == nil ||
		own.Items[0].Content.Title != "已审标题" || own.Items[0].Content.Excerpt != "已审正文 保留空白" {
		t.Fatalf("收藏页面不符，旧分页：%+v，攻略分页：%+v", legacy, own)
	}

	in := guide.CommentInput{Body: "相同文字"}
	root, err := service.CreateComment(ctx, student, "root", "", guideID, in)
	must(err)
	// 首次回执丢失后，读列表不影响这次提交的原键核实。
	_, err = service.ListComments(ctx, student, "", guideID, "", "", 20)
	must(err)
	confirmedComment, err := service.CreateComment(ctx, student, "root", "", guideID, in)
	must(err)
	if confirmedComment.ID == "" || confirmedComment.ID != root.ID {
		t.Fatal("列表读取后的原键核实未返回同一条评论", root, confirmedComment)
	}
	pending, err := service.CommentLocation(ctx, student, "", guideID, root.ID)
	must(err)
	if pending.State != "pending" || pending.Root != nil {
		t.Fatalf("待审定位泄漏公开信息：%+v", pending)
	}
	_, err = service.CommentLocation(ctx, another, "", guideID, root.ID)
	expect(err, command.ErrNotFound)
	history := historyReaderForTest(t, db, cfg, nil, nil)
	checkWithdrawal := func(want bool) {
		t.Helper()
		item := history(t, student, "guide", root.ID)
		if item.Status != "pending" || item.Body != in.Body || slices.Contains(item.AllowedActions, "withdraw") != want {
			t.Fatal("攻略待审评论的撤回资格不符", item.Status, item.AllowedActions)
		}
	}
	checkWithdrawal(true)
	muteID := uuid.NewString()
	must(db.Exec(`INSERT INTO public.penalties(id,account_id,level,action_kind,violation_ref,content_version,starts_at,ends_at,reason_ref)
		VALUES (?,?,'general','mute',?,1,now()-interval '1 minute',now()-interval '1 minute'+interval '168 hours',?)`,
		muteID, actor, uuid.NewString(), uuid.NewString()).Error)
	checkWithdrawal(false)
	_, err = service.WithdrawComment(ctx, student, "muted-withdraw", "", guideID, root.ID)
	expect(err, command.ErrForbidden)
	must(db.Model(&entity.Penalty{}).Where("id=?", muteID).Update("revoked_at", time.Now()).Error)
	checkWithdrawal(true)
	_, err = service.DecideComment(ctx, reviewer, "root-review", "", root.ID, guide.CommentDecision{Decision: "approve", ExpectedVersion: 1})
	must(err)
	score(103)
	replyInput := guide.CommentInput{Body: in.Body, ReplyToCommentID: &root.ID}
	write, probe := command.WithCommentSave(ctx, false), command.WithCommentSave(ctx, true)
	for _, call := range []context.Context{probe, write, probe} {
		_, err = service.CreateComment(call, student, "guide-late-reply", "", guideID, replyInput)
		expect(err, command.ErrCommentNotAccepted)
	}
	rejected, err := service.CreateComment(write, student, "rejected-reply", "", guideID, replyInput)
	must(err)
	replay, err := service.CreateComment(probe, student, "rejected-reply", "", guideID, replyInput)
	must(err)
	if replay.ID != rejected.ID {
		t.Fatal("核实攻略回复应沿用原编号")
	}
	changed := replyInput
	changed.Body = "改动后的回复"
	_, err = service.CreateComment(probe, student, "rejected-reply", "", guideID, changed)
	expect(err, command.ErrIdempotencyConflict)
	for range 2 {
		_, err = service.DecideComment(ctx, reviewer, "reply-rejected-review", "", rejected.ID, guide.CommentDecision{ExpectedVersion: 1, Decision: "reject", Reason: "测试意见"})
		must(err)
	}
	var notices []entity.Notification
	must(db.Where("target_ref=? AND type='guide_comment_rejected'", rejected.ID).Find(&notices).Error)
	if len(notices) != 1 || notices[0].RecipientID != actor {
		t.Fatal("攻略驳回通知应只到达本人一次")
	}
	reply, err := service.CreateComment(ctx, student, "reply", "", guideID, replyInput)
	must(err)
	if reply.RootID == nil || *reply.RootID != root.ID {
		t.Fatalf("回复未归楼：%+v", reply)
	}
	list, err := service.ListAdminComments(ctx, reviewer, "review", "pending", "", 20)
	must(err)
	if len(list.Items) != 1 || list.Items[0].ID != reply.ID || list.Items[0].GuideTitle != "已审标题" {
		t.Fatalf("审核队列错误：%+v", list)
	}
	_, err = service.DecideComment(ctx, reviewer, "reply-review", "", reply.ID, guide.CommentDecision{Decision: "approve", ExpectedVersion: 1})
	must(err)
	score(104)
	location, err := service.CommentLocation(ctx, student, "", guideID, reply.ID)
	must(err)
	if location.State != "visible" || location.TargetID != reply.ID || location.RootID != root.ID ||
		len(location.Replies) != 1 || location.Replies[0].ReplyToLabel != "同名账号" {
		t.Fatalf("回复定位错误：%+v", location)
	}
	must(db.Model(&entity.Account{}).Where("id=?", actor).Update("verification", "verified").Error)
	location, err = service.CommentLocation(ctx, student, "", guideID, reply.ID)
	must(err)
	if location.Root.AuthorUnverified || location.Replies[0].AuthorUnverified {
		t.Fatalf("认证标签未刷新：%+v", location)
	}
	_, err = service.WithdrawComment(ctx, student, "root-withdraw", "", guideID, root.ID)
	must(err)
	score(103)
	location, err = service.CommentLocation(ctx, student, "", guideID, reply.ID)
	must(err)
	if location.Root == nil || location.Root.Body != nil || location.Replies[0].ReplyToLabel != "不可见的评论" {
		t.Fatalf("撤回后应保留占位及回复：%+v", location)
	}
	thread, err := service.CommentThread(command.WithCommentExperience(ctx), student, "", guideID, root.ID)
	must(err)
	if !thread.Root.Tombstone || thread.Root.ReplyCount != 1 || len(thread.Replies) != 1 || thread.Replies[0].ID != reply.ID {
		t.Fatal("撤回占位单根核对错误", thread)
	}
	_, err = service.CreateComment(ctx, student, "child-of-withdrawn", "", guideID, guide.CommentInput{Body: "不可再回复", ReplyToCommentID: &reply.ID})
	expect(err, command.ErrNotFound)
	// 被隐藏的根不能借撤回占位继续暴露子回复。
	must(db.Model(&entity.CommunityGuideComment{}).Where("id=?", root.ID).Update("hidden", true).Error)
	score(102)
	_, err = service.CommentThread(command.WithCommentExperience(ctx), student, "", guideID, root.ID)
	expect(err, command.ErrNotFound)
	must(db.Model(&entity.CommunityGuideComment{}).Where("id=?", root.ID).Update("hidden", false).Error)
	score(103)
	hidden := true
	_, err = service.SetCommentVisibility(ctx, moderator, "hide-reply", "", reply.ID, guide.CommentVisibilityInput{
		Hidden: &hidden, Reason: "复核后隐藏", ExpectedVersion: 2,
	})
	must(err)
	score(102)
	hidden = false
	_, err = service.SetCommentVisibility(ctx, moderator, "show-reply", "", reply.ID, guide.CommentVisibilityInput{
		Hidden: &hidden, Reason: "恢复评论", ExpectedVersion: 3,
	})
	must(err)
	score(103)
	var visibilityActions []entity.CommunityGuideAction
	must(db.Where("target_id=? AND operation='comment.visibility'", reply.ID).Order("changed_at").Find(&visibilityActions).Error)
	if len(visibilityActions) != 2 {
		t.Fatal("回复处置没有各记录一次", visibilityActions)
	}
	var audited struct {
		Hidden         bool   `json:"hidden"`
		Version        int64  `json:"version"`
		PublicAttempt  string `json:"public_attempt"`
		PublicRevision int64  `json:"public_revision"`
		GuideID        string `json:"guide_id"`
		RootID         string `json:"root_id"`
	}
	must(json.Unmarshal(visibilityActions[0].After, &audited))
	if !audited.Hidden || audited.Version != 3 || audited.PublicAttempt == "" || audited.PublicRevision != 1 ||
		audited.GuideID != guideID || audited.RootID != root.ID {
		t.Fatal("回复处置缺少已审稿件或根评论信息", audited)
	}
	// 窗口外恢复不会从恢复时重新计分。
	must(db.Model(&entity.CommunityGuideComment{}).Where("id=?", reply.ID).Update("published_at", now.Add(-8*24*time.Hour)).Error)
	score(102)
	recommend = false
	_, err = service.SetRecommendation(ctx, curator, "cancel-recommend", "", guideID, guide.RecommendationInput{
		Recommended: &recommend, ExpectedVersion: 2,
	})
	must(err)
	score(2)
	_, err = service.SaveRecommendationSettings(ctx, curator, "home-two", "", guide.RecommendationSettingsInput{DisplayCount: 2, ExpectedVersion: 1})
	must(err)
	ids, err := service.RecommendedIDsFromDB(ctx, db)
	must(err)
	if !slices.Equal(ids, []string{guideID, third}) {
		t.Fatalf("推荐顺序 %v", ids)
	}
	results, err := service.ListRecommendations(ctx, curator, "", 1)
	must(err)
	if len(results.Items) != 1 || results.Items[0].ID != guideID || results.NextCursor == "" || results.DisplayCount != 2 {
		t.Fatalf("推荐工作台分页错误：%+v", results)
	}
	next, err := service.ListRecommendations(ctx, curator, results.NextCursor, 1)
	must(err)
	if len(next.Items) != 1 || next.Items[0].ID != third || next.Items[0].Rank != 2 || !next.Items[0].OnHome {
		t.Fatalf("推荐工作台下一页错误：%+v", next)
	}
	t.Run("分页中榜单和配置变化时清除旧游标", func(t *testing.T) {
		must(db.Model(&entity.CommunityGuide{}).Where("id=?", second).Update("recommended", true).Error)
		_, err := service.ListRecommendations(ctx, curator, results.NextCursor, 1)
		expect(err, guide.ErrRankChanged)
		must(db.Model(&entity.CommunityGuide{}).Where("id=?", second).Update("recommended", false).Error)
		_, err = service.SaveRecommendationSettings(ctx, curator, "home-one", "", guide.RecommendationSettingsInput{DisplayCount: 1, ExpectedVersion: 2})
		must(err)
		_, err = service.ListRecommendations(ctx, curator, results.NextCursor, 1)
		expect(err, guide.ErrRankChanged)
		_, err = service.SaveRecommendationSettings(ctx, curator, "home-two-again", "", guide.RecommendationSettingsInput{DisplayCount: 2, ExpectedVersion: 3})
		must(err)
	})
	t.Run("旧版首页游标在配置变化后提示重新分页", func(t *testing.T) {
		secret, err := securedata.LookupDigest(cursorKey, "community_guide_private_inputs", "v1")
		must(err)
		sign := func(raw []byte) []byte {
			mac := hmac.New(sha256.New, secret)
			_, err := mac.Write(raw)
			must(err)
			return mac.Sum(nil)
		}
		scope, err := json.Marshal([]string{curatorID, "1", "", "", "home"})
		must(err)
		legacy, err := json.Marshal(struct {
			Actor string
			Heat  int64
			At    time.Time
			ID    string
		}{base64.RawURLEncoding.EncodeToString(sign(append([]byte("guide.cursor.scope\x00recommendation:"), scope...))), 2, now, guideID})
		must(err)
		encoded := append(sign(legacy), legacy...)
		filters := guide.RecommendationFilters{Scope: "home"}
		_, err = service.SearchRecommendations(ctx, curator, base64.RawURLEncoding.EncodeToString(encoded), 1, filters)
		expect(err, guide.ErrRankChanged)
		encoded[0] ^= 1
		_, err = service.SearchRecommendations(ctx, curator, base64.RawURLEncoding.EncodeToString(encoded), 1, filters)
		expect(err, command.ErrInvalid)
	})
	t.Run("展示数与分值使用同一数据库快照", func(t *testing.T) {
		const name = "test:change_rank_after_settings_read"
		var interleaved bool
		must(db.Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
			if interleaved || tx.Statement.Schema == nil ||
				tx.Statement.Schema.Table != (entity.CommunityGuideRecommendationSetting{}).TableName() {
				return
			}
			interleaved = true
			must(db.Transaction(func(writer *gorm.DB) error {
				if err := writer.Model(&entity.CommunityGuideRecommendationSetting{}).Where("id=1").Update("display_count", 1).Error; err != nil {
					return err
				}
				return writer.Model(&entity.CommunityGuide{}).Where("id=?", second).Update("recommended", true).Error
			}))
		}))
		defer func() {
			must(db.Callback().Query().Remove(name))
			must(db.Model(&entity.CommunityGuideRecommendationSetting{}).Where("id=1").Update("display_count", 2).Error)
			must(db.Model(&entity.CommunityGuide{}).Where("id=?", second).Update("recommended", false).Error)
		}()
		page, err := service.ListRecommendations(ctx, curator, "", 20)
		must(err)
		if !interleaved || page.DisplayCount != 2 || len(page.Items) != 3 ||
			page.Items[0].ID != guideID || page.Items[2].ID != second || page.Items[2].TotalHeat != 0 || page.Items[2].OnHome {
			t.Fatal("排行混入读配置后才写入的新分值", interleaved, page)
		}
	})
	t.Run("标题分类与首页状态使用未筛选的全局名次", func(t *testing.T) {
		must(db.Model(&entity.CommunityGuideAttempt{}).Where("guide_id = ?", second).
			Updates(map[string]any{"title": "竞赛 Search% _", "category": "competition"}).Error)
		must(db.Model(&entity.CommunityGuide{}).Where("id = ?", second).Update("recommended", true).Error)
		must(db.Model(&entity.CommunityGuideRecommendationSetting{}).Where("id = 1").Update("display_count", 1).Error)
		// 用两篇都有加分的攻略验证筛选仍保留互动更高的全局榜首。
		must(db.Model(&entity.CommunityGuide{}).Where("id = ?", guideID).Update("recommended", true).Error)
		page, err := service.SearchRecommendations(ctx, curator, "", 20, guide.RecommendationFilters{
			Keyword: "  SEARCH% _  ", Category: "competition", Scope: "recommended",
		})
		must(err)
		if len(page.Items) != 1 || page.Items[0].Rank != 2 || page.Items[0].OnHome ||
			page.Items[0].TotalHeat != 100 || page.Items[0].Category != "competition" {
			t.Fatalf("筛选后名次或首页状态错误：%+v", page)
		}
		page, err = service.SearchRecommendations(ctx, curator, "", 1, guide.RecommendationFilters{Scope: "recommended"})
		must(err)
		if len(page.Items) != 1 || !page.Items[0].OnHome || page.NextCursor == "" {
			t.Fatalf("推荐分页错误：%+v", page)
		}
		_, err = service.SearchRecommendations(ctx, curator, page.NextCursor, 1, guide.RecommendationFilters{Scope: "available"})
		expect(err, command.ErrInvalid)
		_, err = service.SearchRecommendations(ctx, curator, page.NextCursor, 1, guide.RecommendationFilters{Category: "competition", Scope: "recommended"})
		expect(err, command.ErrInvalid)
		_, err = service.SearchRecommendations(ctx, moderator, "", 1, guide.RecommendationFilters{Scope: "home"})
		expect(err, command.ErrForbidden)
		must(db.Model(&entity.CommunityGuide{}).Where("id IN ?", []string{guideID, second}).Update("recommended", false).Error)
		must(db.Model(&entity.CommunityGuideRecommendationSetting{}).Where("id = 1").Update("display_count", 2).Error)
	})
	must(db.Model(&entity.CommunityGuide{}).Where("id=?", guideID).Update("hidden", true).Error)
	for _, flag := range []bool{false, true} {
		got, err := service.SetRecommendation(ctx, curator, uuid.NewString(), "", guideID, guide.RecommendationInput{
			Recommended: &flag, ExpectedVersion: 3,
		})
		expect(err, command.ErrNotFound)
		if got.Title != "" || got.TotalHeat != 0 {
			t.Fatal("下架后操作返回了受限资料", got)
		}
	}
	_, err = service.SetRecommendation(ctx, curator, "cancel-recommend", "", guideID, guide.RecommendationInput{
		Recommended: &recommend, ExpectedVersion: 2,
	})
	expect(err, command.ErrNotFound)
	ids, err = service.RecommendedIDsFromDB(ctx, db)
	must(err)
	if !slices.Equal(ids, []string{third, second}) {
		t.Fatalf("下架后推荐未补位：%v", ids)
	}
	_, _, err = guide.ReadInteractionSummary(ctx, db, guideID)
	expect(err, command.ErrNotFound)

	windowRoot, err := service.CreateComment(ctx, student, "window-root", "", second, in)
	must(err)
	_, err = service.DecideComment(ctx, reviewer, "window-root-review", "", windowRoot.ID, guide.CommentDecision{Decision: "approve", ExpectedVersion: 1})
	must(err)
	var replies []string
	windowInput := guide.CommentInput{Body: in.Body, ReplyToCommentID: &windowRoot.ID}
	for i := 0; i < 11; i++ {
		row, err := service.CreateComment(ctx, student, uuid.NewString(), "", second, windowInput)
		must(err)
		_, err = service.DecideComment(ctx, reviewer, uuid.NewString(), "", row.ID, guide.CommentDecision{Decision: "approve", ExpectedVersion: 1})
		must(err)
		replies = append(replies, row.ID)
	}
	near, err := service.CommentLocation(ctx, student, "", second, replies[5])
	must(err)
	if len(near.Replies) != 9 || near.Replies[4].ID != replies[5] ||
		near.RepliesBeforeCursor == "" || near.RepliesAfterCursor == "" {
		t.Fatalf("跨页回复窗口错误：%+v", near)
	}
	prior, err := service.ListComments(ctx, student, "", second, windowRoot.ID, near.RepliesBeforeCursor, 20)
	must(err)
	later, err := service.ListComments(ctx, student, "", second, windowRoot.ID, near.RepliesAfterCursor, 20)
	must(err)
	if len(prior.Items) != 1 || prior.Items[0].ID != replies[0] || prior.NextCursor != "" ||
		len(later.Items) != 1 || later.Items[0].ID != replies[10] || later.NextCursor != "" {
		t.Fatalf("窗口两端的补页错误：%+v %+v", prior, later)
	}
	_, err = service.ListComments(ctx, another, "", second, windowRoot.ID, near.RepliesAfterCursor, 20)
	expect(err, command.ErrInvalid)
	t.Run("推荐操作同键回读只使用一个公开快照", func(t *testing.T) {
		id := published(owner, now)
		on := true
		input := guide.RecommendationInput{Recommended: &on, ExpectedVersion: 1}
		initial, err := service.SetRecommendation(ctx, curator, "snapshot-recommend", "", id, input)
		must(err)
		const callback = "test:change_guide_after_recommendation_read"
		interleaved := false
		must(db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
			if interleaved || tx.Statement.Schema == nil || tx.Statement.Schema.Table != (entity.CommunityGuide{}).TableName() {
				return
			}
			interleaved = true
			must(db.Transaction(func(writer *gorm.DB) error {
				if err := writer.Model(&entity.CommunityGuide{}).Where("id=?", id).
					Updates(map[string]any{"recommended": false, "recommendation_version": initial.Version + 1}).Error; err != nil {
					return err
				}
				return writer.Model(&entity.CommunityGuideAttempt{}).Where("guide_id=?", id).
					Update("title", "新的已审标题").Error
			}))
		}))
		defer func() { must(db.Callback().Query().Remove(callback)) }()
		prior, err := service.SetRecommendation(ctx, curator, "snapshot-recommend", "", id, input)
		must(err)
		if !interleaved || prior != initial || !prior.Recommended || prior.RecommendationBonus != 100 || prior.TotalHeat != 100 {
			t.Fatal("单次回读混入了稍后写入的标题或计分", interleaved, prior, initial)
		}
		current, err := service.SetRecommendation(ctx, curator, "snapshot-recommend", "", id, input)
		must(err)
		if current.Title != "新的已审标题" || current.Recommended || current.RecommendationBonus != 0 ||
			current.TotalHeat != 0 || current.Version != prior.Version+1 {
			t.Fatal("后续回读未返回完整的新状态", current)
		}
	})
}
