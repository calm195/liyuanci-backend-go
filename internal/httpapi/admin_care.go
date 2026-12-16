package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/modules/adminauth"
)

// RegisterAdminCare 配置接口与游客公共目录、本人关怀卡分开鉴权。
func RegisterAdminCare(r *gin.Engine, s *adminauth.Service, legacy adminauth.LegacyCare) {
	handler := func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		token, ok := bearer(c)
		if !ok {
			return
		}
		if c.Request.URL.RawQuery != "" {
			adminError(c, adminauth.ErrInvalid)
			return
		}
		var key string
		var in *adminauth.CareInput
		if c.Request.Method == http.MethodPut {
			key, ok = idempotency(c)
			if !ok {
				return
			}
			in = &adminauth.CareInput{}
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 256<<10)
			if strictJSON(c, in) != nil {
				adminError(c, adminauth.ErrInvalid)
				return
			}
		}
		out, err := s.CareConfiguration(c.Request.Context(), token, key, c.GetString("request_id"), legacy, in)
		if err != nil {
			adminError(c, err)
			return
		}
		adminResult(c, http.StatusOK, out)
	}
	r.GET("/api/v1/admin/care-resources", handler)
	r.PUT("/api/v1/admin/care-resources", handler)
}
