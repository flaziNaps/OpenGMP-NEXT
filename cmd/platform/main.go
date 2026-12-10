// Platform 命令启动平台服务，处理认证与项目管理请求。
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/auth"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
)

// main 设置日志格式。服务启动或运行失败时，返回非零退出码，让部署工具能识别失败。
func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(logger); err != nil {
		logger.Error("platform stopped", "error", err.Error())
		os.Exit(1)
	}
}

// run 管理服务及其依赖的生命周期，收到退出信号后先等待正在处理的请求。
func run(logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	// 收到 Ctrl+C 或部署系统的停止命令后，通知服务准备退出。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return errors.New("invalid PostgreSQL configuration")
	}
	if cfg.DatabaseURL == "" {
		// 未提供完整数据库连接地址时，沿用 Docker Compose 使用的数据库名称、账号和密码。
		if name := os.Getenv("POSTGRES_DB"); name != "" {
			db.ConnConfig.Database = name
		}
		if name := os.Getenv("POSTGRES_USER"); name != "" {
			db.ConnConfig.User = name
		}
		if password, ok := os.LookupEnv("POSTGRES_PASSWORD"); ok {
			db.ConnConfig.Password = password
		}
	}
	// 用户和项目模块共用 PostgreSQL 连接池，由服务统一关闭。
	pool, err := pgxpool.NewWithConfig(ctx, db)
	if err != nil {
		return errors.New("could not configure PostgreSQL")
	}
	defer pool.Close()
	// Redis 保存短期登录记录和会话。设置连接、读取和写入的最长等待时间。
	rdb := redis.NewClient(&redis.Options{
		Addr: cfg.RedisAddr, Password: cfg.RedisPassword,
		DialTimeout: 2 * time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second,
		ContextTimeoutEnabled: true,
	})
	defer rdb.Close()
	// 先从 OpenGMS 查询它提供的登录和令牌接口。查询成功后才开始接收请求。
	client, err := auth.Discover(ctx, cfg)
	if err != nil {
		return err
	}
	gin.SetMode(gin.ReleaseMode)
	server := &http.Server{
		Addr: cfg.HTTPAddr, Handler: auth.Router(cfg, client, pool, rdb, logger),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 20 * time.Second, IdleTimeout: 60 * time.Second,
	}
	// 让 HTTP 服务在后台接收请求，主流程等待启动错误或停止信号。
	result := make(chan error, 1)
	go func() { result <- server.ListenAndServe() }()
	logger.Info("platform starting", "addr", cfg.HTTPAddr)
	select {
	case err := <-result:
		if !errors.Is(err, http.ErrServerClosed) {
			return errors.New("HTTP server could not serve on HTTP_ADDR")
		}
	case <-ctx.Done():
		// 停止接收新请求，并给已经开始处理的请求最多十秒完成。
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return server.Shutdown(shutdown)
	}
	return nil
}
