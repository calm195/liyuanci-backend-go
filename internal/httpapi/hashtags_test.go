package httpapi

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/modules/wish"
)

func TestHashtagRoute(t *testing.T) {
	r := gin.New()
	calls := 0
	RegisterHashtags(r, func(_ context.Context, token, rid, tag, cursor string, limit int) (wish.HashtagPage, error) {
		calls++
		if token != "" || tag != "＃校园" || cursor != "" || limit != 20 {
			t.Fatal("输入不符", token, tag, cursor, limit)
		}
		return wish.HashtagPage{Items: []wish.HashtagItem{}}, nil
	})
	path := "/api/v1/content/hashtags"
	for _, tc := range []struct {
		query, header string
		status        int
	}{
		{"?tag=%EF%BC%83%E6%A0%A1%E5%9B%AD", "", 200}, {"", "", 400}, {"?tag=", "", 400}, {"?tag=x&tag=y", "", 400},
		{"?tag=x&limit=51", "", 400}, {"?tag=x&cursor=", "", 400}, {"?tag=x&extra=1", "", 400}, {"?tag=x&limit=%ZZ", "", 400},
		{"?tag=x", "Basic abc", 401},
	} {
		req := httptest.NewRequest("GET", path+tc.query, nil)
		if tc.header != "" {
			req.Header.Set("Authorization", tc.header)
		}
		response := httptest.NewRecorder()
		r.ServeHTTP(response, req)
		if response.Code != tc.status {
			t.Errorf("%s 返回 %d, 期望 %d", tc.query, response.Code, tc.status)
		}
	}
	if calls != 1 {
		t.Fatal("非法输入进入领域服务", calls)
	}
}
