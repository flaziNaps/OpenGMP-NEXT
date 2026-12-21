package platform

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/auth"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/data"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/file"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/httpapi"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/model"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/project"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/user"
)

// Router 注册 Platform 的 HTTP 路由，并统一校验受保护请求的身份。
// 认证和项目路由共用传入的 PostgreSQL 连接池。
func Router(cfg config.Config, client *auth.Client, pool *pgxpool.Pool, rdb *redis.Client, logger *slog.Logger) *gin.Engine {
	h := httpapi.Errors{Log: logger}
	router := gin.New()
	// 限流使用直接连接的来源地址，防止有人伪造请求头来冒充其他来源。
	_ = router.SetTrustedProxies(nil)
	router.Use(func(c *gin.Context) {
		// 告诉浏览器不要缓存认证响应，也不要把当前页面地址作为来源转发。
		c.Header("Cache-Control", "no-store")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("X-Content-Type-Options", "nosniff")
		// 遇到程序内部异常时，给客户端返回统一错误。
		defer func() {
			if recover() != nil && !c.Writer.Written() {
				h.Fail(c, http.StatusInternalServerError, "internal_error")
			}
		}()
		c.Next()
	})
	auth.Register(router, cfg, client, pool, rdb, logger)
	project.Register(router.Group("/api/v1/projects"), pool, project.Endpoint(auth.CurrentUserID, h))
	data.Register(router.Group("/api/v1"), pool, cfg.Data, auth.CurrentUserID, h.DatabaseFailure)
	model.Register(router.Group("/api/v1"), pool, cfg.Model, auth.CurrentUserID, h.DatabaseFailure)
	router.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	router.GET("/readyz", func(c *gin.Context) { ready(c, pool, rdb, h) })
	return router
}

// ready 检查 PostgreSQL 迁移和 Redis 是否可用，供部署工具判断能否开始分发流量。
func ready(c *gin.Context, pool *pgxpool.Pool, rdb *redis.Client, h httpapi.Errors) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	if !localReady(ctx, pool, rdb) {
		h.Fail(c, http.StatusServiceUnavailable, "not_ready")
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ready"})
}

func localReady(ctx context.Context, pool *pgxpool.Pool, rdb *redis.Client) bool {
	return user.NewRepository(pool).Ready(ctx) == nil && project.Ready(ctx, pool) == nil &&
		model.Ready(ctx, pool) == nil && data.Ready(ctx, pool) == nil &&
		file.Ready(ctx, pool) == nil && rdb.Ping(ctx).Err() == nil
}
