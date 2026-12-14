package platform_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/file"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/storage"
)

func (f *fileFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	_, err := f.db.Exec(t.Context(), sql, args...)
	checkFile(t, err)
}

func (f *fileFixture) restart(t *testing.T) *storage.Local {
	t.Helper()
	o, err := storage.NewLocal(f.cfg.Root)
	checkFile(t, err)
	t.Cleanup(func() { o.Close() })
	_, err = file.New(t.Context(), f.db, o, f.cfg, slog.Default())
	checkFile(t, err)
	return o
}

func (f *fileFixture) stop(t *testing.T) {
	f.service.StopUploads()
	f.app.server.Close()
	checkFile(t, f.objects.Close())
}

func (f *fileFixture) key(t *testing.T, id string) string {
	var k string
	checkFile(t, f.db.QueryRow(t.Context(), "SELECT storage_key::text FROM files WHERE id=$1::text::uuid", id).Scan(&k))
	return k
}

// TestFileRecovery 验证冲突对象保护、清理故障、删除重试及重复恢复。
func TestFileRecovery(t *testing.T) {
	f := filesApp(t, func(c *config.File) { c.Quota = 80 })
	for _, e := range []error{io.ErrClosedPipe, storage.ErrUncertain, storage.ErrExists} {
		f.objects.putErr = e
		f.post(t, "failed", "a", "", "", 500)
		f.usage(t, 0, 0)
	}
	var collision string
	checkFile(t, f.db.QueryRow(t.Context(), "SELECT storage_key::text FROM files WHERE failure_code='exists'").Scan(&collision))
	f.objects.putErr = storage.ErrCleanup
	f.post(t, "cleanup", "b", "", "", 503)
	f.usage(t, 0, 8)
	f.objects.putErr = nil
	keep := meta(t, f.post(t, "ready", "abc", "", "", 201))
	key := f.key(t, keep.ID)
	del := meta(t, f.post(t, "delete", "d", "", "", 201))
	f.objects.deleteErr = storage.ErrUncertain
	f.send(t, "DELETE", "/"+del.ID, "", 500)
	f.send(t, "DELETE", "/"+del.ID, "", 409)
	f.send(t, "GET", "/"+del.ID+"/content", "", 404)
	f.post(t, "pending", "x", "tail", "", 500)
	f.usage(t, 4, 16)
	f.stop(t)
	wrong, err := storage.NewLocal(t.TempDir() + "/wrong")
	checkFile(t, err)
	defer wrong.Close()
	if _, err = file.New(t.Context(), f.db, wrong, f.cfg, slog.Default()); err == nil {
		t.Fatal("wrong root accepted")
	}
	for range 2 {
		o := f.restart(t)
		for k, want := range map[string]int64{key: 3, collision: 8} {
			info, err := o.Stat(t.Context(), k)
			if err != nil || info.Size != want {
				t.Fatal(info, err)
			}
		}
		checkFile(t, o.Close())
		var count int
		checkFile(t, f.db.QueryRow(t.Context(), `SELECT count(*) FROM file_usage WHERE used_bytes=3 AND reserved_bytes=0
 AND NOT EXISTS(SELECT FROM files WHERE status IN ('UPLOADING','DELETING'))`).Scan(&count))
		if count != 1 {
			t.Fatal("recovery")
		}
	}
	f.exec(t, "UPDATE file_usage SET used_bytes=0")
	o, err := storage.NewLocal(f.cfg.Root)
	checkFile(t, err)
	defer o.Close()
	if _, err = file.New(t.Context(), f.db, o, f.cfg, slog.Default()); err == nil {
		t.Fatal("usage mismatch accepted")
	}
}

// TestFileDBFailures 通过 PostgreSQL 约束模拟结算和删除意图失败。
func TestFileDBFailures(t *testing.T) {
	f := filesApp(t, nil)
	f.exec(t, "ALTER TABLE files ADD CONSTRAINT reject_ready CHECK(status <> 'READY')")
	f.post(t, "fail", "123", "", "", 503)
	f.usage(t, 0, 0)
	f.exec(t, "ALTER TABLE files DROP CONSTRAINT reject_ready")
	a := meta(t, f.post(t, "ok", "abc", "", "", 201))
	path := "/" + a.ID
	f.exec(t, "ALTER TABLE files ADD CONSTRAINT reject_delete CHECK(status <> 'DELETING')")
	f.send(t, "DELETE", path, "", 503)
	f.send(t, "GET", path+"/content", "", 200)
	f.exec(t, "ALTER TABLE files DROP CONSTRAINT reject_delete, ADD CONSTRAINT reject_done CHECK(status <> 'DELETED')")
	f.send(t, "DELETE", path, "", 503)
	f.usage(t, 3, 0)
	if _, err := f.objects.Stat(t.Context(), f.key(t, a.ID)); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal(err)
	}
	f.exec(t, "ALTER TABLE files DROP CONSTRAINT reject_done")
	f.stop(t)
	f.restart(t)
	var used int
	checkFile(t, f.db.QueryRow(t.Context(), "SELECT used_bytes FROM file_usage").Scan(&used))
	if used != 0 {
		t.Fatal(used)
	}
}

// TestFileMissing 验证大小不符和对象缺失时拒绝下载且不更改计量。
func TestFileMissing(t *testing.T) {
	f := filesApp(t, nil)
	a := meta(t, f.post(t, "a", "123", "", "", 201))
	f.exec(t, "UPDATE files SET size_bytes=2")
	f.send(t, "HEAD", "/"+a.ID+"/content", "", 500)
	f.exec(t, "UPDATE files SET size_bytes=3")
	checkFile(t, f.objects.Delete(t.Context(), f.key(t, a.ID)))
	f.send(t, "GET", "/"+a.ID+"/content", "", 500)
	f.usage(t, 3, 0)
}

// stalled 用真实 TCP 连接只发送文件头，使上传停在读取文件内容的位置。
func (f *fileFixture) stalled(t *testing.T) net.Conn {
	t.Helper()
	addr := f.app.server.Listener.Addr().String()
	c, err := net.DialTimeout("tcp", addr, time.Second)
	checkFile(t, err)
	t.Cleanup(func() { c.Close() })
	checkFile(t, c.SetDeadline(time.Now().Add(5*time.Second)))
	req, _ := http.NewRequest("POST", f.base, nil)
	req.Header = f.headers.Clone()
	for _, cookie := range f.client.Jar.Cookies(req.URL) {
		req.AddCookie(cookie)
	}
	_, err = fmt.Fprintf(c, "POST /api/v1/files HTTP/1.1\r\nHost: %s\r\nContent-Length: 180\r\nContent-Type: multipart/form-data; boundary=test\r\n", addr)
	checkFile(t, err)
	checkFile(t, req.Header.Write(c))
	_, err = io.WriteString(c, "\r\n--test\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a\"\r\n\r\nx")
	checkFile(t, err)
	f.waitUsage(t, 8)
	return c
}

func (f *fileFixture) waitUsage(t *testing.T, want int) {
	t.Helper()
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		var got int
		checkFile(t, f.db.QueryRow(t.Context(), "SELECT coalesce(sum(reserved_bytes),0) FROM file_usage").Scan(&got))
		if got == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("reservation timeout")
}

// TestFileAdmission 在挂起上传期间验证用户、平台、磁盘和超时保护。
func TestFileAdmission(t *testing.T) {
	for _, mode := range []string{"user", "global", "disk", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			f := filesApp(t, func(c *config.File) {
				switch mode {
				case "user":
					c.PerUser = 1
				case "global":
					c.Global = 1
				case "timeout":
					c.Timeout = 400 * time.Millisecond
				case "disk":
					c.MinFree = 10
				}
			})
			if mode == "disk" {
				f.objects.free = 20
			}
			c := f.stalled(t)
			var pending string
			checkFile(t, f.db.QueryRow(t.Context(), "SELECT id::text FROM files WHERE status='UPLOADING'").Scan(&pending))
			f.send(t, "GET", "/"+pending+"/content", "", 404)
			switch mode {
			case "timeout":
				r, err := http.ReadResponse(bufio.NewReader(c), nil)
				checkFile(t, err)
				r.Body.Close()
				if r.StatusCode != 408 {
					t.Fatal(r.StatusCode)
				}
			case "global":
				f.client = browser(t)
				_, f.headers = loginProjectUser(t, f.app, f.client, "project-user-b")
				f.post(t, "x", "x", "", "", 429)
			case "user":
				f.post(t, "x", "x", "", "", 429)
			case "disk":
				f.post(t, "x", "x", "", "", 507)
			}
			c.Close()
			f.waitUsage(t, 0)
			f.post(t, "x", "x", "", "", 201)
		})
	}
}

// TestFileProcessCrash 在登记后分别于写入中和发布后终止进程，重开独占目录执行恢复。
func TestFileProcessCrash(t *testing.T) {
	if root := os.Getenv("FILE_CHILD_ROOT"); root != "" {
		ctx := t.Context()
		cfg, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
		checkFile(t, err)
		cfg.ConnConfig.RuntimeParams["search_path"] = os.Getenv("FILE_CHILD_SCHEMA")
		db, err := pgxpool.NewWithConfig(ctx, cfg)
		checkFile(t, err)
		o, err := storage.NewLocal(root)
		checkFile(t, err)
		key := uuid.NewV4().String()
		_, err = db.Exec(ctx, `WITH u AS (UPDATE file_usage SET reserved_bytes=8 RETURNING user_id)
INSERT INTO files(owner_id,id,storage_key,name,original_name,media_type,status,reserved_bytes)
SELECT user_id,gen_random_uuid(),$1::text::uuid,'x','x','text/plain','UPLOADING',8 FROM u`, key)
		checkFile(t, err)
		pause := func() { fmt.Println("registered"); os.Stdin.Read(make([]byte, 1)) }
		if os.Getenv("FILE_CHILD_STAGE") == "writing" {
			_, err = o.Put(ctx, key, io.MultiReader(strings.NewReader("x"), pauseReader{pause}))
		} else {
			_, err = o.Put(ctx, key, strings.NewReader("x"))
		}
		checkFile(t, err)
		pause()
		return
	}
	f := filesApp(t, nil)
	keep := meta(t, f.post(t, "keep", "abc", "", "", 201))
	f.stop(t)
	for _, stage := range []string{"writing", "published"} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFileProcessCrash$")
		cmd.Env = append(os.Environ(), "FILE_CHILD_ROOT="+f.cfg.Root, "FILE_CHILD_SCHEMA="+f.db.Config().ConnConfig.RuntimeParams["search_path"], "FILE_CHILD_STAGE="+stage)
		stdin, err := cmd.StdinPipe()
		checkFile(t, err)
		defer stdin.Close()
		out, err := cmd.StdoutPipe()
		checkFile(t, err)
		checkFile(t, cmd.Start())
		line, err := bufio.NewReader(out).ReadString('\n')
		checkFile(t, err)
		if line != "registered\n" {
			t.Fatal(line)
		}
		checkFile(t, cmd.Process.Kill())
		if cmd.Wait() == nil {
			t.Fatal("child survived")
		}
		o := f.restart(t)
		f.waitUsage(t, 0)
		_, err = o.Stat(t.Context(), f.key(t, keep.ID))
		checkFile(t, err)
		checkFile(t, o.Close())
	}
}

type pauseReader struct{ pause func() }

func (r pauseReader) Read([]byte) (int, error) { r.pause(); return 0, io.EOF }

type pausedDownload struct {
	io.ReadSeekCloser
	started, resume chan struct{}
}

func (p *pausedDownload) Read(buf []byte) (int, error) {
	if p.started != nil {
		close(p.started)
		p.started = nil
		select {
		case <-p.resume:
		case <-time.After(5 * time.Second):
			return 0, context.DeadlineExceeded
		}
	}
	return p.ReadSeekCloser.Read(buf)
}

func (o *faultStore) OpenSeek(ctx context.Context, k string) (io.ReadSeekCloser, error) {
	r, err := o.Local.OpenSeek(ctx, k)
	if err != nil || o.readStarted == nil {
		return r, err
	}
	return &pausedDownload{r, o.readStarted, o.resumeRead}, nil
}

// TestFileDownloadDelete 在第一块读取前暂停，删除后新请求被拒，已有句柄仍能读完。
func TestFileDownloadDelete(t *testing.T) {
	f := filesApp(t, nil)
	path := "/" + meta(t, f.post(t, "x", "abc", "", "", 201)).ID
	f.objects.readStarted = make(chan struct{})
	f.objects.resumeRead = make(chan struct{})
	done := make(chan response, 1)
	go func() {
		r, err := projectRequest(f.client, "GET", f.base+path+"/content", nil, "")
		if err != nil {
			t.Error(err)
		}
		done <- r
	}()
	select {
	case <-f.objects.readStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("missing stream")
	}
	f.send(t, "DELETE", path, "", 204)
	f.send(t, "GET", path+"/content", "", 404)
	close(f.objects.resumeRead)
	r := <-done
	if r.status != 200 || string(r.body) != "abc" {
		t.Fatal(r.status)
	}
	f.usage(t, 0, 0)
}

// TestFileLowerQuota 验证配额下调后保留旧内容，并拒绝新增直到用量降至限额内。
func TestFileLowerQuota(t *testing.T) {
	pool, rdb := infrastructure(t)
	portal := mockPortal(t)
	limits := config.File{Root: t.TempDir() + "/root", MaxSize: 8, Quota: 8, Global: 1, PerUser: 1, Timeout: time.Minute}
	var path string
	for _, quota := range []int64{8, 2} {
		limits.Quota = quota
		o, err := storage.NewLocal(limits.Root)
		checkFile(t, err)
		s, err := file.New(t.Context(), pool, o, limits, slog.Default())
		checkFile(t, err)
		app := startAppWithPortal(t, pool, rdb, portal, 999, true, s)
		c := browser(t)
		_, h := loginProjectUser(t, app, c, "project-user-a")
		f := fileFixture{client: c, headers: h, base: app.server.URL + "/api/v1/files", cfg: limits}
		if quota == 8 {
			path = "/" + meta(t, f.post(t, "x", "abc", "", "", 201)).ID
		} else {
			f.usage(t, 3, 0)
			f.post(t, "x", "z", "", "1", 409)
			f.send(t, "GET", path+"/content", "", 200)
			f.send(t, "DELETE", path, "", 204)
			f.post(t, "x", "z", "", "1", 201)
			f.usage(t, 1, 0)
		}
		s.StopUploads()
		app.server.Close()
		checkFile(t, o.Close())
	}
}
