package httpapi

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

type commentBoundaryService struct {
	WishComments
	calls int
	input wish.CommentInput
}

func (s *commentBoundaryService) SaveComment(_ context.Context, _, _, _, _, _ string, in wish.CommentInput) (wish.Comment, error) {
	s.calls++
	s.input = in
	return wish.Comment{ID: uuid.NewString(), Status: "pending_scan"}, nil
}

// TestWishCommentOptionalFields 验证最小合法请求不会被可选字段误拒；所有坏输入明确返回400。
func TestWishCommentOptionalFields(t *testing.T) {
	s := &commentBoundaryService{}
	r := New(zap.NewNop(), nil)
	RegisterWishComments(r, s)
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"body":"补充信息","expected_post_version":1,"expected_comments_epoch":1}`, 202},
		{`{"body":"补充信息","kind":"author_supplement","expected_post_version":1,"expected_comments_epoch":1}`, 202},
		{`{"body":"缺失版本"}`, 400},
		{`{"body":null,"expected_post_version":1,"expected_comments_epoch":1}`, 400},
		{`{"body":"a","body":"b","expected_post_version":1,"expected_comments_epoch":1}`, 400},
		{`{"body":"a","unknown":1,"expected_post_version":1,"expected_comments_epoch":1}`, 400},
	} {
		q := httptest.NewRequest("POST", "/api/v1/wishes/"+uuid.NewString()+"/comments", strings.NewReader(tc.body))
		q.Header.Set("Authorization", "Bearer synthetic")
		q.Header.Set("Idempotency-Key", uuid.NewString())
		q.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		r.ServeHTTP(out, q)
		if out.Code != tc.status || out.Body.Len() == 0 {
			t.Fatalf("status=%d body=%s", out.Code, out.Body.String())
		}
	}
	if s.calls != 2 {
		t.Fatal("非法请求进入领域", s.calls)
	}
}

// TestCommentCommandProtocol 保证坏头、坏外层和降级写入在到达领域层前即被拦截。
func TestCommentCommandProtocol(t *testing.T) {
	service := &commentBoundaryService{}
	router := New(zap.NewNop(), nil)
	enabled := true
	router.Use(CommentExperience(nil, func() CommentSwitches { return CommentSwitches{Enabled: enabled, Wish: true} }))
	RegisterWishComments(router, service)
	original := `{"body":"评论","expected_profile_version":1,"expected_post_version":1,"expected_comments_epoch":1,"identity":{"mode":"anonymous"}}`
	wrapped := `{"original_request":` + original + `}`
	for _, test := range []struct {
		version, probe []string
		body           string
		open           bool
		status         int
	}{
		{[]string{"1"}, nil, original, true, 202},
		{[]string{"1"}, nil, original, false, 409},
		{[]string{"1"}, []string{"1"}, wrapped, false, 202},
		{[]string{"1"}, []string{"1"}, original, true, 400},
		{[]string{"1"}, nil, wrapped, true, 400},
		{nil, []string{"1"}, wrapped, true, 400},
		{[]string{"1", "1"}, nil, original, true, 400},
		{[]string{"2"}, nil, original, true, 400},
		{[]string{"1"}, []string{"1", "1"}, wrapped, true, 400},
		{[]string{"1"}, nil, strings.Replace(original, `"anonymous"`, `"anonymous","label":"代传"`, 1), true, 400},
		{[]string{"1"}, nil, `{"body":"缺失身份","expected_post_version":1,"expected_comments_epoch":1}`, true, 400},
	} {
		enabled = test.open
		req := httptest.NewRequest("POST", "/api/v1/wishes/"+uuid.NewString()+"/comments", strings.NewReader(test.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer synthetic")
		req.Header.Set("Idempotency-Key", uuid.NewString())
		for _, v := range test.version {
			req.Header.Add("X-Comment-Experience-Version", v)
		}
		for _, v := range test.probe {
			req.Header.Add("X-Comment-Reconcile", v)
		}
		result := httptest.NewRecorder()
		router.ServeHTTP(result, req)
		if result.Code != test.status || result.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("版本 %v，核实 %v，返回 %d，期望 %d", test.version, test.probe, result.Code, test.status)
		}
	}
	if service.calls != 2 {
		t.Fatal("非法请求进入领域层", service.calls)
	}
}
