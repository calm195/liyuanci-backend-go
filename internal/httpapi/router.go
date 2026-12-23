package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
)

// Readiness 检查依赖是否具备处理请求的条件。
type Readiness func(context.Context) error

// New 构建包含日志、异常恢复和健康检查端点的 HTTP 路由。
func New(log *zap.Logger, ready Readiness) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	_ = r.SetTrustedProxies(nil)
	r.Use(func(c *gin.Context) {
		start := time.Now()
		ctx, cache := contentquery.TraceCache(c.Request.Context())
		c.Request = c.Request.WithContext(ctx)
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			c.AbortWithStatus(http.StatusInternalServerError)
			return
		}
		requestID := hex.EncodeToString(id[:])
		c.Header("X-Request-ID", requestID)
		c.Set("request_id", requestID)
		// 仅已注册的学生卡上传路由在处理器内按文件预算限流；不能按客户端Content-Type放宽其他入口。
		if c.Request.Method != http.MethodPost || c.FullPath() != studentCardUploadPath {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, requestBodyLimit(c))
		}
		// 外层中间件在异常恢复和处理函数结束后记录最终状态。
		c.Next()
		elapsed := time.Since(start)
		log.Info("HTTP请求处理完成",
			// 告警按最终status而非日志级别判断HTTP失败。
			zap.String("event", "http_request_completed"),
			zap.String("request_id", requestID),
			zap.String("method", c.Request.Method),
			zap.String("path", c.FullPath()),
			zap.Int("status", c.Writer.Status()),
			zap.Duration("duration", elapsed),
			zap.Int64("duration_us", elapsed.Microseconds()),
			zap.String("candidate_cache", cache.Outcome()), zap.String("candidate_group", cache.Group()),
			zap.String("content_rate", c.GetString("content_rate")),
		)
	}, func(c *gin.Context) {
		defer func() {
			if recovered := recover(); recovered != nil {
				// panic 值可能包含敏感信息，因此只保留请求关联信息，不记录其内容。
				log.Error("请求处理发生异常", zap.String("event", "http_panic"), zap.String("request_id", c.GetString("request_id")))
				c.AbortWithStatusJSON(500, gin.H{
					"code":       500,
					"message":    "服务内部错误",
					"error_code": "INTERNAL_ERROR",
					"request_id": c.GetString("request_id"),
				})
			}
		}()
		c.Next()
	})
	// 能力解析也在计时和异常恢复范围内。
	r.Use(func(c *gin.Context) {

		const header = "X-Content-Notice-Version"
		path := c.Request.URL.Path
		if strings.HasPrefix(path, "/api/v1/") && !strings.HasPrefix(path, "/api/v1/admin/") {
			c.Request = c.Request.WithContext(contentquery.WithTopicsCapability(c.Request.Context(), c.GetHeader("X-Content-Topics-Version") == "2"))
			c.Request = c.Request.WithContext(contentquery.WithNoticeVersion(c.Request.Context(), c.GetHeader(header) == "2"))
			c.Request = c.Request.WithContext(contentquery.WithAuthorVerificationBadge(c.Request.Context(), c.GetHeader(contentquery.AuthorVerificationBadgeHeader) == "1"))
			if c.Request.Method == http.MethodGet {
				c.Writer.Header().Add("Vary", header)
				c.Writer.Header().Add("Vary", "X-Content-Topics-Version")
				c.Writer.Header().Add("Vary", contentquery.AuthorVerificationBadgeHeader)
			}
		}
		c.Next()
	})
	r.GET("/healthz", func(c *gin.Context) { c.JSON(200, gin.H{"status": "ok"}) })
	r.GET("/readyz", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if err := ready(ctx); err != nil {
			c.JSON(503, gin.H{"status": "unavailable"})
			return
		}
		c.JSON(200, gin.H{"status": "ready"})
	})
	// 尚未实现的业务入口不返回模拟成功，也不暴露模板示例。
	r.NoRoute(func(c *gin.Context) {
		c.JSON(404, gin.H{"code": 404, "message": "资源不可用", "error_code": "NOT_FOUND", "request_id": c.GetString("request_id")})
	})
	return r
}
