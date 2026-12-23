package httpapi

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// TestTaskBoxReadNegotiation 新读取回显只在成功且受支持时出现，拒绝错误、重复或单独的版本头。
func TestTaskBoxReadNegotiation(t *testing.T) {
	const readHeader = "X-Task-Box-Read-Version"
	router := gin.New()
	router.Use(WishIdentityCapability())
	for _, path := range []string{"/api/v1/wishes", "/api/v1/other"} {
		router.GET(path, func(c *gin.Context) {
			if c.Query("fail") == "1" {
				adminError(c, command.ErrForbidden)
				return
			}
			adminResult(c, 200, gin.H{})
		})
	}
	router.POST("/api/v1/wishes", func(c *gin.Context) { c.Status(201) })
	RegisterTaskBox(router, nil)
	for _, tc := range []struct {
		path, method, base string
		versions           []string
		code               int
		echo               string
	}{
		{"wishes", "GET", "", nil, 200, ""},
		{"wishes", "GET", "1", nil, 200, ""},
		{"wishes", "GET", "", []string{"2"}, 400, ""},
		{"wishes", "GET", "1", []string{"2", "2"}, 400, ""},
		{"wishes", "GET", "1", []string{"3"}, 400, ""},
		{"wishes", "POST", "1", []string{"2"}, 400, ""},
		{"wishes", "GET", "1", []string{"2"}, 200, "2"},
		{"wishes?fail=1", "GET", "1", []string{"2"}, 403, ""},
		{"other", "GET", "1", []string{"2"}, 200, ""},
		{"me/task-boxes/home", "GET", "1", nil, 409, ""},
		{"task-box-categories?limit=1&limit=2", "GET", "1", []string{"2"}, 400, ""},
		{"me/task-boxes/home?owner_id=other", "GET", "1", []string{"2"}, 400, ""},
	} {
		req := httptest.NewRequest(tc.method, "/api/v1/"+tc.path, nil)
		if tc.base != "" {
			req.Header.Set("X-Task-Box-Version", tc.base)
		}
		for _, v := range tc.versions {
			req.Header.Add(readHeader, v)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != tc.code || rec.Header().Get(readHeader) != tc.echo {
			t.Fatalf("%s 读能力校验错误，状态 %d", tc.path, rec.Code)
		}
	}
}
