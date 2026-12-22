// Package platform 组装平台服务路由和本地存储的生命周期。
package platform

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/access"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/auth"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/file"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/storage"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/user"
)

// Serve 接管监听器，恢复文件后开始处理请求。上下文取消时停止上传并等待在途请求退出。
// client 为空时执行发现，门户暂时不可达时保留本地服务。
// 返回后调用方可以安全关闭共享数据库和会话连接。
func Serve(ctx context.Context, listener net.Listener, cfg config.Config, limits config.File, client *auth.Client, pool *pgxpool.Pool, rdb *redis.Client, logger *slog.Logger) error {
	defer listener.Close()
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	ready := localReady(check, pool, rdb)
	cancel()
	if !ready {
		return errors.New("platform dependencies not ready")
	}
	if client == nil {
		var err error
		client, err = auth.StartupClient(ctx, cfg)
		if err != nil {
			return err
		}
		if client == nil {
			logger.Warn("门户暂不可达，登录时重试发现")
		}
	}
	objects, err := storage.NewLocal(limits.Root)
	if err != nil {
		return errors.New("storage initialization failed")
	}
	defer func() {
		if objects.Close() != nil {
			logger.Error("存储关闭失败")
		}
	}()
	files, err := file.New(ctx, pool, objects, limits, logger)
	if err != nil {
		return errors.New("file initialization failed: check migrations, storage binding and usage")
	}
	if _, enabled := os.LookupEnv("ACCESS_SECRET_FILE"); enabled {
		stop, e := (access.Service{Pool: pool, Files: files, TicketMaxBytes: cfg.TicketMaxBytes}).Listen(ctx, logger)
		if e != nil {
			return e
		}
		defer stop()
	}
	router := Router(cfg, client, pool, rdb, logger)
	files.Register(router.Group("/api/v1/files"), auth.CurrentUserID)
	files.RegisterRecovery(router.Group("/api/v1/admin/files", auth.RequireRole(user.RoleAdmin)), auth.CurrentUserID)
	// 强制断开网络后仍须等在途补偿结束，才能交还根目录独占权。
	var gate sync.RWMutex
	stopped := false
	defer func() {
		gate.Lock()
		stopped = true
		gate.Unlock()
	}()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gate.RLock()
		defer gate.RUnlock()
		if stopped {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		router.ServeHTTP(w, r)
	})
	server := &http.Server{
		Addr: cfg.HTTPAddr, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 20 * time.Second, IdleTimeout: 60 * time.Second,
	}
	// 让 HTTP 服务在后台接收请求，主流程等待启动错误或停止信号。
	result := make(chan error, 1)
	go func() { result <- server.Serve(listener) }()
	logger.Info("platform starting", "addr", cfg.HTTPAddr)
	select {
	case err := <-result:
		if !errors.Is(err, http.ErrServerClosed) {
			files.StopUploads()
			_ = server.Close()
			return errors.New("HTTP server could not serve on HTTP_ADDR")
		}
	case <-ctx.Done():
		// 停止接收新请求，并给已经开始处理的请求最多十秒完成。
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		files.StopUploads()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return err
		}
	}
	return nil
}
