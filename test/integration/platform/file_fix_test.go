package platform_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/file"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/storage"
)

// RollbackUpload 将已有的删除故障注入扩展到带归属校验的上传回滚。
func (o *faultStore) RollbackUpload(ctx context.Context, key, id string, n int64) error {
	if o.deleteErr != nil {
		return o.deleteErr
	}
	return o.Local.RollbackUpload(ctx, key, id, n)
}

type fixStore struct {
	*storage.Local
	original string
	extra    error
	stage    string
	drop     *atomic.Bool
}

func (s fixStore) Put(ctx context.Context, key string, r io.Reader) (storage.Result, error) {
	pause := func() { fmt.Println("paused"); os.Stdin.Read(make([]byte, 1)) }
	switch s.stage {
	case "registered":
		pause()
	case "writing":
		r = io.MultiReader(io.LimitReader(r, 1), pauseReader{pause})
	}
	if s.original != "" {
		if _, err := s.Local.Put(ctx, key, strings.NewReader(s.original)); err != nil {
			return storage.Result{}, err
		}
	}
	res, err := s.Local.Put(ctx, key, r)
	if s.stage == "published" && err == nil {
		pause()
	}
	if s.drop != nil && errors.Is(err, storage.ErrExists) {
		s.drop.Store(true)
	}
	return res, errors.Join(err, s.extra)
}

type markerConn struct {
	net.Conn
	armed, fired *atomic.Bool
}

func (c markerConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if bytes.Contains(p[:n], []byte("UPDATE 1\x00")) && c.armed.CompareAndSwap(true, false) {
		c.fired.Store(true)
		c.Close()
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

func fixApp(t *testing.T, db *pgxpool.Pool, rdb *redis.Client, cfg config.File, store fixStore) *fileFixture {
	o, err := storage.NewLocal(cfg.Root)
	checkFile(t, err)
	t.Cleanup(func() { o.Close() })
	store.Local = o
	service, err := file.New(t.Context(), db, store, cfg, slog.Default())
	checkFile(t, err)
	app := startAppWithPortal(t, db, rdb, mockPortal(t), 999, true, service)
	c := browser(t)
	owner, h := loginProjectUser(t, app, c, "project-user-a")
	return &fileFixture{db: db, app: app, client: c, headers: h, owner: owner, base: app.server.URL + "/api/v1/files", cfg: cfg, objects: &faultStore{Local: o}, service: service}
}

func fixConfig(root string) config.File {
	return config.File{Root: root, MaxSize: 8, Quota: 16, Timeout: time.Minute, Global: 2, PerUser: 1}
}

// 一个隔离库只登记一个文件，同时核对行、账户、对象字节与临时区。
func (f *fileFixture) fixState(t *testing.T, status, reason, body string, used, reserved int64, tmp int) string {
	t.Helper()
	var id, key, state, code string
	var n int64
	checkFile(t, f.db.QueryRow(t.Context(), "SELECT id::text,storage_key::text,status,coalesce(failure_code,''),reserved_bytes FROM files").Scan(&id, &key, &state, &code, &n))
	if state != status || code != reason || n != reserved {
		t.Fatalf("状态 %s 原因 %q 预留 %d", state, code, n)
	}
	f.assertDB(t, "SELECT used_bytes=$1 AND reserved_bytes=$2 FROM file_usage", used, reserved)
	b, err := os.ReadFile(filepath.Join(f.cfg.Root, "objects", key))
	if body == "" {
		if !os.IsNotExist(err) {
			t.Fatal("应无正式对象", err)
		}
	} else if err != nil || string(b) != body {
		t.Fatal("正式对象不符", err)
	}
	entries, err := os.ReadDir(filepath.Join(f.cfg.Root, "tmp"))
	checkFile(t, err)
	if len(entries) != tmp {
		t.Fatal("临时项数", len(entries))
	}
	return id
}

// TestFileFixRecovery 验证冲突、清理、目录同步与标记提交结果的组合。
func TestFileFixRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, original string
		extra          error
		block, drop    bool
		reason         string
	}{
		{"lostSmall", "x", nil, true, false, ""},
		{"lostEqual", "original", storage.ErrCleanup, true, false, ""},
		{"known", "original", nil, false, false, "exists"},
		{"cleanup", "", storage.ErrCleanup, false, false, "cleanup"},
		{"both", "original", storage.ErrCleanup, false, false, "exists_cleanup"},
		{"lostReply", "original", storage.ErrCleanup, false, true, "exists_cleanup"},
		{"lostAll", "", errors.Join(storage.ErrUncertain, storage.ErrCleanup), true, false, ""},
		{"uncertain", "", errors.Join(storage.ErrUncertain, storage.ErrCleanup), false, false, "uncertain_cleanup"},
		{"all", "x", errors.Join(storage.ErrUncertain, storage.ErrCleanup), false, false, "exists_uncertain_cleanup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, rdb := infrastructure(t)
			store := fixStore{original: tc.original, extra: tc.extra}
			var armed, fired atomic.Bool
			if tc.drop {
				cfg := db.Config()
				if cfg.ConnConfig.TLSConfig != nil {
					t.Skip("回包注入需要明文隔离库")
				}
				dial := cfg.ConnConfig.DialFunc
				cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
					c, err := dial(ctx, network, addr)
					if err != nil {
						return nil, err
					}
					return markerConn{c, &armed, &fired}, nil
				}
				var err error
				db, err = pgxpool.NewWithConfig(t.Context(), cfg)
				checkFile(t, err)
				t.Cleanup(db.Close)
				store.drop = &armed
			}
			f := fixApp(t, db, rdb, fixConfig(t.TempDir()+"/root"), store)
			if tc.block {
				f.exec(t, "ALTER TABLE files ADD CONSTRAINT reject_marker CHECK (failure_code IS NULL)")
			}
			f.exec(t, "UPDATE users SET role='admin'")
			if tc.reason == "exists" {
				f.post(t, "new", "12345678", "", "", 500)
				f.fixState(t, "FAILED", "exists", tc.original, 0, 0, 0)
				f.stop(t)
			} else {
				f.post(t, "new", "12345678", "", "", 503)
				if tc.drop && !fired.Load() {
					t.Fatal("未丢弃标记回包")
				}
				if tc.block {
					f.exec(t, "ALTER TABLE files DROP CONSTRAINT reject_marker")
				}
				body := tc.original
				if body == "" {
					body = "12345678"
				}
				for range 2 {
					id := f.fixState(t, "UPLOADING", tc.reason, body, 0, 8, 0)
					f.api(t, "POST", "/admin/files/"+id+"/recover", "", 409)
				}
				f.stop(t)
				bad := filepath.Join(f.cfg.Root, "tmp", "put-"+uuid.NewV4().String())
				checkFile(t, os.Mkdir(bad, 0700))
				if o, err := storage.NewLocal(f.cfg.Root); err == nil {
					o.Close()
					t.Fatal("清理异常仍启动")
				} else if !errors.Is(err, storage.ErrCleanup) {
					t.Fatal(err)
				}
				f.fixState(t, "UPLOADING", tc.reason, body, 0, 8, 1)
				checkFile(t, os.Remove(bad))
			}
			for range 2 {
				o := f.restart(t)
				if tc.block && tc.original != "" {
					f.fixState(t, "UPLOADING", "", tc.original, 0, 8, 0)
				} else {
					code := tc.reason
					if code == "" {
						code = "interrupted"
					}
					f.fixState(t, "FAILED", code, tc.original, 0, 0, 0)
				}
				checkFile(t, o.Close())
			}
		})
	}
}

// TestFileFixCrash 在真正的 HTTP 上传中终止子进程，独占重启两次核对回滚。
func TestFileFixCrash(t *testing.T) {
	if root := os.Getenv("FIX_CHILD_ROOT"); root != "" {
		cfg, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
		checkFile(t, err)
		cfg.ConnConfig.RuntimeParams["search_path"] = os.Getenv("FIX_CHILD_SCHEMA")
		db, err := pgxpool.NewWithConfig(t.Context(), cfg)
		checkFile(t, err)
		defer db.Close()
		rdb := redis.NewClient(&redis.Options{Addr: os.Getenv("TEST_REDIS_ADDR"), Password: os.Getenv("TEST_REDIS_PASSWORD")})
		defer rdb.Close()
		f := fixApp(t, db, rdb, fixConfig(root), fixStore{stage: os.Getenv("FIX_CHILD_STAGE")})
		f.post(t, "new", "12345678", "", "", 201)
		t.Fatal("未暂停")
	}
	for _, stage := range []string{"registered", "writing", "published"} {
		t.Run(stage, func(t *testing.T) {
			db, _ := infrastructure(t)
			f := &fileFixture{db: db, cfg: fixConfig(t.TempDir() + "/root")}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFileFixCrash$")
			cmd.Env = append(os.Environ(), "FIX_CHILD_ROOT="+f.cfg.Root, "FIX_CHILD_SCHEMA="+db.Config().ConnConfig.RuntimeParams["search_path"], "FIX_CHILD_STAGE="+stage)
			in, err := cmd.StdinPipe()
			checkFile(t, err)
			defer in.Close()
			out, err := cmd.StdoutPipe()
			checkFile(t, err)
			checkFile(t, cmd.Start())
			line, err := bufio.NewReader(out).ReadString('\n')
			checkFile(t, err)
			if line != "paused\n" {
				t.Fatal(line)
			}
			checkFile(t, cmd.Process.Kill())
			if cmd.Wait() == nil {
				t.Fatal("子进程未异常退出")
			}
			body, tmp := "", 0
			if stage == "published" {
				body = "12345678"
			}
			if stage == "writing" {
				tmp = 1
			}
			f.fixState(t, "UPLOADING", "", body, 0, 8, tmp)
			for range 2 {
				o := f.restart(t)
				f.fixState(t, "FAILED", "interrupted", "", 0, 0, 0)
				checkFile(t, o.Close())
			}
		})
	}
}

// TestFileFixDeadline 验证非上传操作在真实锁等待到期后不改变文件或容量。
func TestFileFixDeadline(t *testing.T) {
	f := filesApp(t, nil)
	id := f.upload(t, "abc")
	router := gin.New()
	router.Use(func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 250*time.Millisecond)
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	})
	f.service.Register(router.Group("/files"), func(*gin.Context) string { return f.owner })
	for _, req := range []struct{ method, suffix string }{{"GET", ""}, {"GET", "/content"}, {"DELETE", ""}} {
		tx, err := f.db.Begin(t.Context())
		checkFile(t, err)
		defer tx.Rollback(context.Background())
		_, err = tx.Exec(t.Context(), "LOCK TABLE files IN ACCESS EXCLUSIVE MODE")
		checkFile(t, err)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(req.method, "/files/"+id+req.suffix, nil))
		checkFile(t, tx.Commit(t.Context()))
		if w.Code != 503 || !strings.Contains(w.Body.String(), "file_unavailable") {
			t.Fatal(req, w.Code, w.Body.String())
		}
		f.fixState(t, "READY", "", "abc", 3, 0, 0)
	}
	f.exec(t, "UPDATE users SET role='admin'")
	f.objects.deleteErr = storage.ErrUncertain
	f.send(t, "DELETE", "/"+id, "", 500)
	f.objects.deleteErr = nil
	path := "/admin/files/" + id + "/recover"
	_, release := blockBatchFile(t, f, id)
	r := f.api(t, "POST", path, "", 503)
	release()
	if !bytes.Contains(r.body, []byte("file_unavailable")) {
		t.Fatal(string(r.body))
	}
	f.fixState(t, "DELETING", "", "abc", 3, 0, 0)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	waitUntil(t, ctx, func() bool { return f.db.Stat().AcquiredConns() == 0 })
	f.api(t, "POST", path, "", 204)
	f.api(t, "POST", path, "", 404)
	f.fixState(t, "DELETED", "", "", 0, 0, 0)
}

// TestFileFixRestart 验证回滚删除后结算失败的下一次启动不会漏计或重复退款。
func TestFileFixRestart(t *testing.T) {
	f := filesApp(t, nil)
	f.objects.putErr = storage.ErrCleanup
	f.post(t, "new", "12345678", "", "", 503)
	id := f.fixState(t, "UPLOADING", "cleanup", "12345678", 0, 8, 0)
	// 相同对象键和字节数，上传编号不匹配时不得删除。
	if err := f.objects.RollbackUpload(t.Context(), f.key(t, id), uuid.NewV4().String(), 8); !errors.Is(err, storage.ErrUnverified) {
		t.Fatal(err)
	}
	f.fixState(t, "UPLOADING", "cleanup", "12345678", 0, 8, 0)
	f.stop(t)
	f.exec(t, "ALTER TABLE files ADD CONSTRAINT reject_settle CHECK (status <> 'FAILED')")
	o, err := storage.NewLocal(f.cfg.Root)
	checkFile(t, err)
	_, err = file.New(t.Context(), f.db, o, f.cfg, slog.Default())
	if err == nil {
		t.Fatal("结算失败仍启动")
	}
	checkFile(t, o.Close())
	f.fixState(t, "UPLOADING", "cleanup", "", 0, 8, 0)
	f.exec(t, "ALTER TABLE files DROP CONSTRAINT reject_settle")
	for range 2 {
		o = f.restart(t)
		f.fixState(t, "FAILED", "cleanup", "", 0, 0, 0)
		checkFile(t, o.Close())
	}
}
