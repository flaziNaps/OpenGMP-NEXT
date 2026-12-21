package platform_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/auth"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/file"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/storage"
)

// TestFilePlatformServer 验证正式服务的初始化、路由保护、关闭和独占锁释放。
func TestFilePlatformServer(t *testing.T) {
	db, rdb := infrastructure(t)
	portal := mockPortal(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	checkFile(t, err)
	cfg := config.Config{HTTPAddr: ln.Addr().String(), Issuer: portal.URL, CookieName: "ogmp_session"}
	client, err := auth.Discover(t.Context(), cfg)
	checkFile(t, err)
	limits := config.File{Root: t.TempDir() + "/root", MaxSize: 32, Quota: 32, PerUser: 1, Global: 1, Timeout: time.Minute}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- platform.Serve(ctx, ln, cfg, limits, client, db, rdb, slog.Default()) }()
	base := "http://" + cfg.HTTPAddr
	requireStatus(t, request(t, noRedirect(), "GET", base+"/readyz", nil, nil), 200)
	requireStatus(t, request(t, noRedirect(), "GET", base+"/api/v1/files", nil, nil), 401)
	cancel()
	checkFile(t, <-done)
	o, err := storage.NewLocal(limits.Root)
	checkFile(t, err)
	checkFile(t, o.Close())
}

// lostCommit 在服务器已返回 COMMIT 确认时丢弃一次响应，使连接池必须重查状态。
type lostCommit struct {
	net.Conn
	count *atomic.Int32
}

func (c *lostCommit) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if bytes.Contains(p[:n], []byte("COMMIT\x00")) && c.count.Add(1) == 3 {
		c.Close()
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

// TestFileLostCommit 验证登记和绑定之后第三次提交（READY）的回包丢失时不会误删。
func TestFileLostCommit(t *testing.T) {
	pool, rdb := infrastructure(t)
	cfg := pool.Config()
	if cfg.ConnConfig.TLSConfig != nil {
		t.Skip("requires local plaintext PostgreSQL test connection")
	}
	dial := cfg.ConnConfig.DialFunc
	var count atomic.Int32
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &lostCommit{conn, &count}, nil
	}
	db, err := pgxpool.NewWithConfig(t.Context(), cfg)
	checkFile(t, err)
	t.Cleanup(db.Close)
	limits := config.File{Root: t.TempDir() + "/root", MaxSize: 8, Quota: 16, PerUser: 1, Global: 1, Timeout: time.Minute}
	o, err := storage.NewLocal(limits.Root)
	checkFile(t, err)
	t.Cleanup(func() { o.Close() })
	s, err := file.New(t.Context(), db, o, limits, slog.Default())
	checkFile(t, err)
	app := startAppWithPortal(t, pool, rdb, mockPortal(t), 999, true, s)
	c := browser(t)
	_, h := loginProjectUser(t, app, c, "project-user-a")
	f := fileFixture{client: c, headers: h, base: app.server.URL + "/api/v1/files", cfg: limits}
	a := meta(t, f.post(t, "ok", "abc", "", "", 201))
	if count.Load() != 3 {
		t.Fatal("missing commit fault", count.Load())
	}
	if string(f.send(t, http.MethodGet, "/"+a.ID+"/content", "", 200).body) != "abc" {
		t.Fatal("lost object")
	}
	f.usage(t, 3, 0)
}

// TestPlatformStartupDependencies 验证本地依赖故障阻止启动，避免将其当作门户故障。
func TestPlatformStartupDependencies(t *testing.T) {
	db, rdb := infrastructure(t)
	portal := mockPortal(t)
	start := func() {
		ln, e := net.Listen("tcp4", "127.0.0.1:0")
		checkFile(t, e)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		limits := config.File{Root: t.TempDir() + "/objects", MaxSize: 8, Quota: 16, Timeout: time.Minute, PerUser: 1, Global: 2}
		if err := platform.Serve(ctx, ln, config.Config{Issuer: portal.URL}, limits, nil, db, rdb, slog.Default()); err == nil || err.Error() != "platform dependencies not ready" {
			t.Fatal("startup did not reject local dependency failure")
		}
	}
	_, err := db.Exec(t.Context(), "ALTER TABLE users RENAME TO unavailable_users")
	checkFile(t, err)
	start()
	_, err = db.Exec(t.Context(), "ALTER TABLE unavailable_users RENAME TO users")
	checkFile(t, err)
	checkFile(t, rdb.Close())
	start()
}
