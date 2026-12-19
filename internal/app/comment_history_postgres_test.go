package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/adapters/local"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
	"github.com/calm195/liyuanci-backend-go/internal/modules/whisper"
	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

// historyReaderForTest 经真实聚合入口读取指定记录，核对当前会话下最终可见的正文和动作。
func historyReaderForTest(t *testing.T, db *gorm.DB, cfg command.Config, wishes *wish.Service, whispers *whisper.Service) func(*testing.T, string, string, string) resourceplaza.HistoryItem {
	t.Helper()
	log := zap.NewNop()
	seed := bytes.Repeat([]byte{42}, 32)
	codec, err := securedata.New(local.Keys{Key: seed, Logger: log}, log)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := resourceplaza.New(db, log, codec, resourceplaza.Config{Command: cfg, Key: seed})
	if err != nil {
		t.Fatal(err)
	}
	router := httpapi.New(log, nil)
	set := serviceSet{wishes: wishes}
	deps := ServiceDependencies{PublicContent: &PublicContentOptions{whispers: whispers}}
	httpapi.RegisterCommentHistory(router, svc, set.historyProvider(deps, ServiceConfig{GuideSubmissionsPaused: new(bool)}))
	return func(t *testing.T, token, source, id string) resourceplaza.HistoryItem {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/me/comment-history?limit=20&source="+source, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var response struct {
			Data struct{ Items []resourceplaza.HistoryItem }
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil {
			t.Fatal("评论历史响应错误", w.Code)
		}
		for _, item := range response.Data.Items {
			if item.ID == id && item.Source == source {
				return item
			}
		}
		t.Fatal("评论历史缺少目标记录", source)
		return resourceplaza.HistoryItem{}
	}
}

// exerciseCommentHistory 复用已完成终审的两条心愿和两条暖评，补齐攻略、课程和任课记录。
func exerciseCommentHistory(t *testing.T, db *gorm.DB, codec *securedata.Codec, cfg command.Config, wishes *wish.Service, whispers *whisper.Service, token string) {
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	log := zap.NewNop()
	svc, e := resourceplaza.New(db, log, codec, resourceplaza.Config{Command: cfg, Key: bytes.Repeat([]byte{42}, 32), CheckCommentText: func(context.Context, *gorm.DB, string, string) error { return nil }})
	must(e)
	hash := sha256.Sum256([]byte(token))
	var owner string
	must(db.Model(&entity.Session{}).Where("token_hash=?", hash[:]).Pluck("account_id", &owner).Error)
	college, teacher, course, off := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	must(db.Exec("INSERT INTO public.learning_colleges VALUES(?, '学院',true,1)", college).Error)
	must(db.Exec("INSERT INTO public.learning_teachers VALUES(?, '教师',?,true,1)", teacher, college).Error)
	must(db.Exec("INSERT INTO public.learning_courses VALUES(?, '课程','general_elective',true,1)", course).Error)
	must(db.Exec("INSERT INTO public.learning_offerings(id,teacher_id,course_id,enabled,version) VALUES(?,?,?,true,1)", off, teacher, course).Error)
	_, e = svc.CourseComments().SubmitComment(context.Background(), token, "", uuid.NewString(), course, resourceplaza.CommentInput{Body: "课程短评"})
	must(e)
	_, e = svc.SubmitComment(context.Background(), token, "", uuid.NewString(), off, resourceplaza.CommentInput{Body: "授课体验"})
	must(e)
	gid := uuid.NewString()
	must(db.Exec("INSERT INTO public.community_guides(id,owner_id,version,title,body,category,status,updated_at) VALUES(?,?,1,'攻略','正文','life','withdrawn',now())", gid, owner).Error)
	at := time.Now().UTC().Add(-time.Second).Truncate(time.Second)
	for range 2 {
		must(db.Create(&entity.CommunityGuideComment{ID: uuid.NewString(), GuideID: gid, AuthorID: &owner, Version: 1, Body: "已隐藏", Status: "pending", SubmittedAt: at}).Error)
	}
	for _, name := range []string{"wish_comments", "whisper_comments", "learning_course_comments", "learning_offering_comments"} {
		must(db.Table("public."+name).Where("author_id=?", owner).UpdateColumn("created_at", at).Error)
	}
	set := serviceSet{wishes: wishes}
	content := &PublicContentOptions{}
	provider := set.historyProvider(ServiceDependencies{PublicContent: content}, ServiceConfig{GuideSubmissionsPaused: new(bool)})
	if provider()["whisper"] != nil {
		t.Fatal("未启用的暖评来源被提前开放")
	}
	content.whispers = whispers
	readers := provider()
	router := httpapi.New(log, nil)
	httpapi.RegisterCommentHistory(router, svc, func() map[string]resourceplaza.HistoryProjector { return readers })
	type page struct {
		Items   []resourceplaza.HistoryItem
		Next    string `json:"next_cursor"`
		Sources map[string]string
	}
	read := func(cursor string) page {
		req := httptest.NewRequest("GET", "/api/v1/me/comment-history?limit=3&cursor="+cursor, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var response struct{ Data page }
		if w.Code != 200 || bytes.Contains(w.Body.Bytes(), []byte(owner)) || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("历史鉴权、缓存或脱敏失败", w.Code)
		}
		must(json.Unmarshal(w.Body.Bytes(), &response))
		return response.Data
	}
	expected := []string{"offering", "course", "guide", "guide", "whisper", "whisper", "wish", "wish"}
	seen := map[string]bool{}
	cursor := ""
	for i, want := range []int{3, 3, 2} {
		p := read(cursor)
		if len(p.Items) != want || len(p.Sources) != 5 || (p.Next == "") != (i == 2) {
			t.Fatal("分页失败", i, len(p.Items), p.Sources)
		}
		for _, r := range p.Items {
			if seen[r.ID] || expected[len(seen)] != r.Source || r.Source == "guide" && r.Body != "" || r.Source != "guide" && r.Body == "" {
				t.Fatal("重复、顺序或正文错误", r.Source, r.Status)
			}
			seen[r.ID] = true
		}
		if i == 0 {
			must(db.Table("public.community_guide_comments").Where("guide_id=?", gid).UpdateColumn("version", 2).Error)
		}
		cursor = p.Next
	}
	original := readers["guide"]
	readers["guide"] = func(_ context.Context, tx *gorm.DB, _ resourceplaza.HistoryViewer, _ string) (resourceplaza.HistoryItem, error) {
		return resourceplaza.HistoryItem{}, tx.Exec("SELECT 1/0").Error
	}
	first := read("")
	if first.Sources["guide"] != "unavailable" || len(first.Items) != 3 || first.Items[2].Source != "whisper" {
		t.Fatal("单源失败影响其他来源", first.Sources)
	}
	readers["guide"] = original
	if read(first.Next).Sources["guide"] != "unavailable" || read("").Sources["guide"] != "ok" {
		t.Fatal("故障游标恢复不符合预期")
	}
}

func TestOwnerHistoryStates(t *testing.T) {
	text := "本人正文"
	for _, status := range []string{"scanning", "pending_scan", "pending_review", "review_pending", "pending"} {
		item := ownerHistory(status, 2, &text, nil, nil, resourceplaza.HistoryTarget{Title: "心愿"})
		if item.Status != "pending" || item.Body != text {
			t.Fatal("待审历史不可读", status)
		}
	}
	for _, status := range []string{"privacy_hold", "isolated", "restricted", "cancelled", "withdrawn", "context_changed"} {
		item := ownerHistory(status, 2, &text, nil, nil, resourceplaza.HistoryTarget{Title: "心愿"})
		if item.Target != nil || item.Body != "" {
			t.Fatal("隐藏引用未清空", status)
		}
	}
}
