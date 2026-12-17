// Compute 命令独占本地运行目录，启动和运行期间核对遗留实例。
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/compute/access"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	m, e := access.Open(ctx)
	if e != nil {
		slog.Error("计算服务初始化失败")
		os.Exit(1)
	}
	defer m.Close()
	slog.Info("计算服务已就绪")
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			m.Reconcile(ctx)
		}
	}
}
