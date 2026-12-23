package httpapi

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestPosterVersions(t *testing.T) {
	for _, tc := range []struct {
		kind            string
		config, content []string
		valid           bool
	}{
		{"brand", []string{"0"}, nil, true},
		{"guide", []string{"5"}, []string{"6"}, true},
		{"brand", nil, nil, false},
		{"brand", []string{"0"}, []string{"1"}, false},
		{"link", nil, nil, true},
		{"whisper", nil, nil, true},
		{"guide", nil, nil, false},
		{"link", []string{"3", "3"}, []string{"1"}, false},
		{"link", []string{"0"}, nil, false},
		{"guide", []string{"01"}, []string{"7"}, false},
		{"whisper", []string{"2"}, []string{"0"}, false},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/?env_version=trial", nil)
		for _, v := range tc.config {
			c.Request.Header.Add("X-Share-Config-Revision", v)
		}
		for _, v := range tc.content {
			c.Request.Header.Add("X-Share-Content-Version", v)
		}
		if _, _, ok := posterRequest(c, tc.kind); ok != tc.valid {
			t.Errorf("版本头校验不符 %+v", tc)
		}
	}
}
