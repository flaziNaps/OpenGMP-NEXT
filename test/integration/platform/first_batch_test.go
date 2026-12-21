package platform_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/delivery"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/access"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/file"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/storage"
)

// TestBatchCollision 验证冲突标记无法持久化时，两种恢复入口都保留原件。
func TestBatchCollision(t *testing.T) {
	for _, mode := range []string{"admin", "restart"} {
		t.Run(mode, func(t *testing.T) {
			f := filesApp(t, nil)
			f.exec(t, "ALTER TABLE files ADD CONSTRAINT reject_marker CHECK (failure_code IS DISTINCT FROM 'exists')")
			f.objects.putErr = storage.ErrExists
			f.post(t, "new", "12345678", "", "", 503)
			f.exec(t, "ALTER TABLE files DROP CONSTRAINT reject_marker")
			var id string
			checkFile(t, f.db.QueryRow(t.Context(), "SELECT id::text FROM files WHERE status='UPLOADING'").Scan(&id))
			path := filepath.Join(f.cfg.Root, "objects", f.key(t, id))
			verify := func() {
				t.Helper()
				b, err := os.ReadFile(path)
				if err != nil || string(b) != "original" {
					t.Errorf("冲突原件丢失，文件不存在=%t", os.IsNotExist(err))
				}
			}
			verify()
			f.usage(t, 0, 8)
			if mode == "admin" {
				f.exec(t, "UPDATE users SET role='admin'")
				r, err := projectRequest(f.client, "POST", f.app.server.URL+"/api/v1/admin/files/"+id+"/recover", f.headers, "")
				checkFile(t, err)
				t.Logf("恢复 HTTP %d", r.status)
			} else {
				f.stop(t)
				f.restart(t)
			}
			verify()
			var status string
			var reserved int64
			checkFile(t, f.db.QueryRow(t.Context(), "SELECT status,reserved_bytes FROM files").Scan(&status, &reserved))
			t.Logf("恢复后 %s，预留 %d", status, reserved)
		})
	}
}

type collisionCleanupStore struct{ *storage.Local }

// 由真实的无覆盖发布产生冲突，只注入临时区清理失败信号。
func (s collisionCleanupStore) Put(ctx context.Context, k string, r io.Reader) (storage.Result, error) {
	if _, err := s.Local.Put(ctx, k, strings.NewReader("original")); err != nil {
		return storage.Result{}, err
	}
	res, err := s.Local.Put(ctx, k, r)
	return res, errors.Join(err, storage.ErrCleanup)
}

// TestBatchCleanup 验证复合错误在独占清理前不能在线退还预留。
func TestBatchCleanup(t *testing.T) {
	db, rdb := infrastructure(t)
	cfg := config.File{Root: t.TempDir() + "/root", MaxSize: 8, Quota: 16, Timeout: time.Minute, Global: 2, PerUser: 1}
	o, err := storage.NewLocal(cfg.Root)
	checkFile(t, err)
	defer o.Close()
	s, err := file.New(t.Context(), db, collisionCleanupStore{o}, cfg, slog.Default())
	checkFile(t, err)
	app := startAppWithPortal(t, db, rdb, mockPortal(t), 999, true, s)
	c := browser(t)
	owner, h := loginProjectUser(t, app, c, "project-user-a")
	f := fileFixture{db: db, app: app, client: c, headers: h, owner: owner, base: app.server.URL + "/api/v1/files", cfg: cfg}
	f.post(t, "new", "12345678", "", "", 503)
	f.usage(t, 0, 8)
	f.exec(t, "UPDATE users SET role='admin'")
	var id string
	checkFile(t, db.QueryRow(t.Context(), "SELECT id::text FROM files WHERE status='UPLOADING'").Scan(&id))
	r, err := projectRequest(c, "POST", app.server.URL+"/api/v1/admin/files/"+id+"/recover", h, "")
	checkFile(t, err)
	if r.status != 409 {
		t.Errorf("独占重启前恢复 HTTP %d，期望 409", r.status)
	}
	b, err := os.ReadFile(filepath.Join(cfg.Root, "objects", f.key(t, id)))
	checkFile(t, err)
	if string(b) != "original" {
		t.Error("原件变化")
	}
	f.usage(t, 0, 8)
}

// TestBatchQuota 仅放大隔离库中的计量元数据，验证项目统计和换件。
func TestBatchQuota(t *testing.T) {
	f := filesApp(t, nil)
	a, b, c := f.upload(t, "a"), f.upload(t, "bb"), f.upload(t, "ccc")
	f.exec(t, "UPDATE files SET size_bytes=5000000001 WHERE id=$1::text::uuid", a)
	f.exec(t, "UPDATE file_usage SET used_bytes=5000000006")
	x, y := f.dataset(t, a, b), f.dataset(t, b)
	p, q := f.projectPath(t, "gee"), f.projectPath(t, "harness")
	for _, path := range []string{p, q} {
		f.api(t, "POST", path+datasets, ref(x), 204)
		f.api(t, "POST", path+datasets, ref(y), 204)
		f.assertQuota(t, path+datasets, 5000000003)
	}
	f.api(t, "PUT", datasets+"/"+x+"/files", fileIDs(b, c), 204)
	for _, path := range []string{p, q} {
		f.assertQuota(t, path+datasets, 5)
	}
}

// blockBatchFile 通过服务端阻塞关系确认请求已进入行锁等待。
func blockBatchFile(t *testing.T, f *fileFixture, id string) (func(), func()) {
	ctx := t.Context()
	tx, err := f.db.Begin(ctx)
	checkFile(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	_, err = tx.Exec(ctx, "SELECT id FROM files WHERE id=$1::text::uuid FOR UPDATE", id)
	checkFile(t, err)
	wait := func() {
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		waitUntil(t, c, func() bool {
			var blocked bool
			checkFile(t, tx.QueryRow(c, "SELECT EXISTS(SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&blocked))
			return blocked
		})
	}
	return wait, func() { checkFile(t, tx.Commit(ctx)) }
}

// TestBatchExpiry 验证文件等锁跨过票据期限后，拒绝传输并归还句柄。
func TestBatchExpiry(t *testing.T) {
	f := filesApp(t, nil)
	id := f.upload(t, "abc")
	key := f.key(t, id)
	s := access.Service{Pool: f.db, Files: f.service}
	ticket, err := s.Issue(t.Context(), f.owner, access.Selection{Files: []string{id}})
	checkFile(t, err)
	secret := rand.Text() + rand.Text()
	body, err := json.Marshal(delivery.Request{ID: ticket.ID, File: id})
	checkFile(t, err)
	req := httptest.NewRequest("POST", "/internal/access/file", bytes.NewReader(body))
	req.Header.Set("X-Service-Key", secret)
	req.Header.Set("X-Access-Token", ticket.Token)
	w := httptest.NewRecorder()
	wait, release := blockBatchFile(t, f, id)
	f.exec(t, "UPDATE data_access SET expires_at=clock_timestamp()+interval '1 second'")
	done := make(chan struct{})
	go func() { defer close(done); s.Handler(secret).ServeHTTP(w, req) }()
	wait()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	waitUntil(t, ctx, func() bool {
		var expired bool
		checkFile(t, f.db.QueryRow(ctx, "SELECT clock_timestamp()>=expires_at FROM data_access").Scan(&expired))
		return expired
	})
	release()
	<-done
	if w.Code != 403 || w.Body.Len() != 0 || f.db.Stat().AcquiredConns() != 0 {
		t.Fatalf("过期后 HTTP %d，正文 %d，连接 %d", w.Code, w.Body.Len(), f.db.Stat().AcquiredConns())
	}
	entries, err := os.ReadDir("/proc/self/fd")
	checkFile(t, err)
	for _, entry := range entries {
		if target, e := os.Readlink("/proc/self/fd/" + entry.Name()); e == nil && filepath.Base(target) == key {
			t.Error("过期读取泄漏句柄")
		}
	}
}

// TestBatchAdmin 验证每次重查角色，并用文件行锁固定删除和恢复窗口。
func TestBatchAdmin(t *testing.T) {
	f := filesApp(t, nil)
	id := f.upload(t, "abc")
	path := "/admin/files/" + id + "/recover"
	url := f.app.server.URL + "/api/v1" + path
	sendProject(t, browser(t), "POST", url, f.headers, "", 401)
	f.exec(t, "UPDATE users SET role='admin'")
	for _, field := range []string{"Origin", csrfHeader} {
		h := f.headers.Clone()
		delete(h, field)
		sendProject(t, f.client, "POST", url, h, "", 403)
	}
	f.api(t, "POST", path, "", 409)
	f.exec(t, "UPDATE users SET role='user'")
	f.api(t, "POST", path, "", 403)
	f.exec(t, "UPDATE users SET role='admin'")
	f.send(t, "GET", "/"+id+"/content", "", 200)
	f.objects.deleteErr = storage.ErrUncertain
	for _, op := range []struct {
		method, endpoint string
		want             int
	}{{"DELETE", f.base + "/" + id, 500}, {"POST", url, 204}} {
		wait, release := blockBatchFile(t, f, id)
		done := make(chan int, 1)
		go func() {
			r, err := projectRequest(f.client, op.method, op.endpoint, f.headers, "")
			if err != nil {
				t.Error(err)
			}
			done <- r.status
		}()
		wait()
		f.api(t, "POST", path, "", 409)
		release()
		if got := <-done; got != op.want {
			t.Fatalf("%s 得到 %d，期望 %d", op.method, got, op.want)
		}
		f.objects.deleteErr = nil
	}
	f.api(t, "POST", path, "", 404)
	f.usage(t, 0, 0)
}

// TestBatchCompensation 在断流后的失败标记写入期间验证恢复互斥。
func TestBatchCompensation(t *testing.T) {
	f := filesApp(t, nil)
	f.exec(t, "UPDATE users SET role='admin'")
	c := f.stalled(t)
	var id string
	checkFile(t, f.db.QueryRow(t.Context(), "SELECT id::text FROM files").Scan(&id))
	wait, release := blockBatchFile(t, f, id)
	checkFile(t, c.Close())
	wait()
	f.api(t, "POST", "/admin/files/"+id+"/recover", "", 409)
	f.usage(t, 0, 8)
	release()
	f.waitUsage(t, 0)
	f.assertDB(t, "SELECT status='FAILED' FROM files")
}

// TestBatchIsolation 比较在线和启动恢复对异常大小与持续存储错误的处理。
func TestBatchIsolation(t *testing.T) {
	f := filesApp(t, nil)
	id := f.upload(t, "abc")
	key := f.key(t, id)
	f.exec(t, "UPDATE users SET role='admin'")
	f.objects.deleteErr = storage.ErrUncertain
	f.send(t, "DELETE", "/"+id, "", 500)
	path := filepath.Join(f.cfg.Root, "objects", key)
	checkFile(t, os.Truncate(path, 2))
	f.api(t, "POST", "/admin/files/"+id+"/recover", "", 500)
	f.usage(t, 3, 0)
	b, err := os.ReadFile(path)
	checkFile(t, err)
	if string(b) != "ab" {
		t.Fatal("异常对象变化")
	}
	f.stop(t)
	for range 2 {
		o := f.restart(t)
		f.assertDB(t, "SELECT status='DELETING' AND (SELECT used_bytes=3 FROM file_usage) FROM files")
		checkFile(t, o.Close())
	}
	checkFile(t, os.Truncate(path, 3))
	o, err := storage.NewLocal(f.cfg.Root)
	checkFile(t, err)
	defer o.Close()
	if _, err = file.New(t.Context(), f.db, &faultStore{Local: o, deleteErr: storage.ErrUncertain}, f.cfg, slog.Default()); err == nil {
		t.Fatal("持续删除错误未阻止启动")
	}
	f.assertDB(t, "SELECT status='DELETING' AND (SELECT used_bytes=3 FROM file_usage) FROM files")
}

// TestBatchUpload 检查长度和额外分段失败后的对象目录与空文件结算。
func TestBatchUpload(t *testing.T) {
	f := filesApp(t, nil)
	f.post(t, "short", "a", "", "2", 400)
	f.post(t, "long", "ab", "", "1", 413)
	f.post(t, "extra", "a", "file", "1", 400)
	f.usage(t, 0, 0)
	f.assertDB(t, "SELECT count(*)=3 AND bool_and(status='FAILED') FROM files")
	entries, err := os.ReadDir(filepath.Join(f.cfg.Root, "objects"))
	checkFile(t, err)
	for _, e := range entries {
		if e.Name() != ".deployment" {
			t.Error("失败上传遗留正式对象")
		}
	}
	id := f.upload(t, "")
	if len(f.send(t, "GET", "/"+id+"/content", "", 200).body) != 0 {
		t.Fatal("空文件返回非空内容")
	}
	f.usage(t, 0, 0)
}

// TestBatchReferences 验证最后一步失败回滚两类关系，以及解除与项目删除的竞争。
func TestBatchReferences(t *testing.T) {
	f := filesApp(t, nil)
	a := f.upload(t, "a")
	d := f.dataset(t, a)
	m := f.model(t, managedBody)
	v := f.version(t, m, "v")
	version := m + "/versions/" + v
	f.api(t, "POST", version+"/files", modelFile(a, "a"), 201)
	f.api(t, "POST", version+"/publish", "", 200)
	for _, suffix := range []string{datasets + "/" + d, "/model-versions/" + v} {
		p := f.projectPath(t, "gee")
		f.api(t, "POST", p+datasets, ref(d), 204)
		f.api(t, "POST", p+"/model-versions", modelRef(v), 204)
		f.exec(t, `CREATE OR REPLACE FUNCTION refuse_detach() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'injected'; END $$`)
		f.exec(t, "CREATE TRIGGER refuse AFTER DELETE ON project_datasets FOR EACH ROW EXECUTE FUNCTION refuse_detach()")
		f.api(t, "DELETE", p, "", 500)
		f.assertQuota(t, p+datasets, 1)
		f.modelPage(t, p+"/model-versions", 1, v)
		f.exec(t, "DROP TRIGGER refuse ON project_datasets")
		f.compete(t, "projects", strings.TrimPrefix(p, "/projects/"), dataCall{"DELETE", p + suffix, ""}, dataCall{"DELETE", p, ""}, [2]int{204, 204}, [2]int{404, 204})
		f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM project_datasets) AND NOT EXISTS(SELECT FROM project_model_versions) AND NOT EXISTS(SELECT FROM projects WHERE deleted_at IS NULL)")
		f.api(t, "GET", datasets+"/"+d, "", 200)
		f.api(t, "GET", version, "", 200)
		f.send(t, "GET", "/"+a+"/content", "", 200)
	}
}

// TestBatchOwner 验证票据所有者与清单文件不符时 File 拒绝读取。
func TestBatchOwner(t *testing.T) {
	f := filesApp(t, nil)
	id := f.upload(t, "abc")
	other, _ := loginProjectUser(t, f.app, browser(t), "project-user-b")
	s := access.Service{Pool: f.db, Files: f.service}
	ticket, err := s.Issue(t.Context(), f.owner, access.Selection{Files: []string{id}})
	checkFile(t, err)
	// 仅在隔离库模拟清单与授权的关联损坏，不修改状态机。
	f.exec(t, "UPDATE data_access SET owner_id=$1::text::uuid", other)
	secret := rand.Text() + rand.Text()
	body, err := json.Marshal(delivery.Request{ID: ticket.ID, File: id})
	checkFile(t, err)
	req := httptest.NewRequest("POST", "/internal/access/file", bytes.NewReader(body))
	req.Header.Set("X-Service-Key", secret)
	req.Header.Set("X-Access-Token", ticket.Token)
	w := httptest.NewRecorder()
	s.Handler(secret).ServeHTTP(w, req)
	if w.Code != 403 || w.Body.Len() != 0 {
		t.Fatal("错误所有者读取未拒绝")
	}
}

// TestBatchRecoveryTimeout 验证非上传操作的锁等待超时符合管理员接口契约。
func TestBatchRecoveryTimeout(t *testing.T) {
	f := filesApp(t, nil)
	id := f.upload(t, "abc")
	f.exec(t, "UPDATE users SET role='admin'")
	f.objects.deleteErr = storage.ErrUncertain
	f.send(t, "DELETE", "/"+id, "", 500)
	f.objects.deleteErr = nil
	wait, release := blockBatchFile(t, f, id)
	done := make(chan response, 1)
	go func() {
		r, err := projectRequest(f.client, "POST", f.app.server.URL+"/api/v1/admin/files/"+id+"/recover", f.headers, "")
		if err != nil {
			t.Error(err)
		}
		done <- r
	}()
	wait()
	r := <-done
	release()
	if r.status != 503 && r.status != 409 {
		var problem struct{ Error string }
		checkFile(t, json.Unmarshal(r.body, &problem))
		t.Errorf("恢复等锁超时得到 HTTP %d %s，期望不可用或冲突", r.status, problem.Error)
	}
	f.usage(t, 3, 0)
	f.assertDB(t, "SELECT status='DELETING' FROM files")
}
