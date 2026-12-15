package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

func TestVersionedCommentLocations(t *testing.T) {
	router := gin.New()
	router.Use(CommentExperience(nil))
	for _, kind := range []string{"wish", "whisper", "guide"} {
		registerCommentLocation(router, kind, func(ctx context.Context, token, rid, parent, id string) (contentquery.CommentLocation[string], error) {
			state := "pending"
			if !contentquery.MatchesCommentVersion(ctx, 2) {
				state = "closed"
			}
			return contentquery.CommentLocation[string]{State: state}, nil
		}, adminError)
	}
	for _, tc := range []struct {
		kind, query string
		versioned   bool
		status      int
		want        string
	}{
		{"wish", "", false, 200, "pending"},
		{"wish", "?expected_content_version=1", false, 400, ""},
		{"wish", "?expected_content_version=1", true, 200, "closed"},
		{"whisper", "?expected_content_version=2", true, 200, "pending"},
		{"guide", "", true, 200, "pending"},
		{"guide", "?expected_content_version=1", true, 400, ""},
		{"wish", "", true, 400, ""},
		{"whisper", "?expected_content_version=1&extra=", true, 400, ""},
		{"wish", "?expected_content_version=2&expected_content_version=2", true, 400, ""},
		{"wish", "?expected_content_version=+2", true, 400, ""},
		{"wish", "?expected_content_version=0", true, 400, ""},
		{"whisper", "?expected_content_version=01", true, 400, ""},
		{"wish", "?expected_content_version=9223372036854775808", true, 400, ""},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me/comment-locations/"+tc.kind+"/parent/comment"+tc.query, nil)
		req.Header.Set("Authorization", "Bearer owner")
		if tc.versioned {
			req.Header.Set("X-Comment-Experience-Version", "1")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("定位参数校验失败 %+v %d %s", tc, rec.Code, rec.Body.String())
		}
	}
}

type sampleCommentThread struct{}

func (sampleCommentThread) CommentThread(ctx context.Context, token, rid, parent, id string) (contentquery.CommentThread[string], error) {
	if parent != "p" || id != "r" || !command.CommentExperience(ctx) {
		return contentquery.CommentThread[string]{}, command.ErrNotFound
	}
	return contentquery.CommentThread[string]{Root: id, Replies: []string{}, ParentContentVersion: 5}, nil
}

func TestCommentThreadAndLocationRate(t *testing.T) {
	var keys []string
	rate := testContentCounter(func(_ context.Context, key string) (bool, error) {
		keys = append(keys, key)
		return !strings.HasPrefix(key, "location:"), nil
	})
	router := gin.New()
	router.Use(ContentRate(rate, nil, func(context.Context, string, bool) (string, error) { return "owner", nil }, time.Minute))
	registerCommentThread[string](router, "wishes/:id/comments/:root_id", "id", "root_id", sampleCommentThread{}, adminError)
	for _, kind := range []string{"wish", "whisper", "guide"} {
		router.GET("/api/v1/me/comment-locations/"+kind+"/:target_id/:comment_id", func(c *gin.Context) { t.Fatal("限流后不应再定位") })
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me/comment-locations/"+kind+"/p/r", nil)
		req.Header.Set("Authorization", "Bearer owner")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != 429 || w.Header().Get("Retry-After") != "60" || keys[len(keys)-1] != "location:account:owner" {
			t.Fatal("三域未共用本人定位额度")
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/wishes/p/comments/r", nil)
	req.Header.Set("Authorization", "Bearer owner")
	req.Header.Set("X-Comment-Experience-Version", "1")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 200 || keys[len(keys)-1] != "account:owner" || !strings.Contains(rec.Body.String(), `"parent_content_version":5`) {
		t.Fatal("单根核对不应占用定位额度", rec.Body.String())
	}
}
