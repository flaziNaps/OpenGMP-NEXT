package platform_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	compute "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/access"
	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/delivery"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/access"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
)

// TestAccessAuthorization 验证交付清单、凭据和占用的完整生命周期。
func TestAccessAuthorization(t *testing.T) {
	f := filesApp(t, nil)
	ctx := t.Context()
	s := access.Service{Pool: f.db, Files: f.service}
	a, b := f.upload(t, "3"), f.upload(t, "4")
	d := f.dataset(t, a)
	conflict := f.dataset(t, a, b)
	m := f.model(t, managedBody)
	_, empty := f.legacyVersion(t)
	v := f.version(t, m, "local")
	path := m + "/versions/" + v
	f.api(t, "POST", path+"/files", modelFile(a, "dir/a"), 201)
	other, _ := loginProjectUser(t, f.app, browser(t), "project-user-b")
	for _, q := range []access.Selection{{Files: []string{a, uuid.NewV4().String()}}, {Versions: []string{v}}, {Versions: []string{empty}}, {Datasets: []string{conflict}}, {Files: []string{a, a}}} {
		if _, e := s.Issue(ctx, f.owner, q); e == nil {
			t.Fatal("invalid selection accepted")
		}
	}
	if _, e := s.Issue(ctx, other, access.Selection{Files: []string{a}}); e == nil {
		t.Fatal("foreign asset")
	}
	f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM data_access)")
	f.api(t, "POST", path+"/publish", "", 200)
	ticket, e := s.Issue(ctx, f.owner, access.Selection{Files: []string{a}, Datasets: []string{d}, Versions: []string{v}})
	checkFile(t, e)
	second, e := s.Issue(ctx, f.owner, access.Selection{Files: []string{a}})
	checkFile(t, e)
	f.api(t, "DELETE", path, "", 409)
	f.api(t, "DELETE", m, "", 409)
	f.api(t, "PUT", datasets+"/"+d+"/files", fileIDs(b), 409)
	f.api(t, "DELETE", datasets+"/"+d, "", 409)
	f.api(t, "PATCH", "/files/"+a, `{"name":"rename"}`, 200)
	p := f.projectPath(t, "gee")
	f.api(t, "POST", p+datasets, ref(d), 204)
	f.api(t, "DELETE", p, "", 204)
	secret, recovery := rand.Text()+rand.Text(), ticket.Recovery()
	h := s.Handler(secret)
	q := delivery.Request{ID: ticket.ID, Key: strings.ToLower(rand.Text())}
	call := func(op, key, token, proof string, want int) string {
		body, _ := json.Marshal(q)
		r := httptest.NewRequest("POST", "/internal/access/"+op, bytes.NewReader(body))
		r.Header.Set("X-Service-Key", key)
		r.Header.Set("X-Access-Token", token)
		r.Header.Set("X-Recovery", proof)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s status %d expected %d", op, w.Code, want)
		}
		return w.Body.String()
	}
	call("issue", secret, "", "", 404)
	call("manifest", "", ticket.Token, "", 403)
	call("manifest", secret, second.Token, "", 403)
	body := call("manifest", secret, ticket.Token, "", 200)
	if strings.Contains(body, "rename") || strings.Contains(body, "storage") || strings.Count(body, a) < 3 {
		t.Fatal("manifest drift")
	}
	q.File = b
	call("file", secret, ticket.Token, "", 403)
	q.File = a
	if call("file", secret, ticket.Token, "", 200) != "3" {
		t.Fatal("content")
	}
	q.File = ""
	call("claim", secret, ticket.Token, recovery, 200)
	key := q.Key
	q.Key = strings.ToLower(rand.Text())
	call("claim", secret, ticket.Token, recovery, 403)
	q.Key = key
	q.Container = strings.Repeat("a", 64)
	call("grant", secret, second.Token, recovery, 403)
	call("grant", secret, ticket.Token, recovery, 200)
	call("grant", secret, ticket.Token, recovery, 200)
	q.Container = strings.Repeat("b", 64)
	call("grant", secret, ticket.Token, recovery, 403)
	call("release", secret, "", recovery, 403)
	q.Container = strings.Repeat("a", 64)
	checkFile(t, s.Revoke(ctx, f.owner, ticket.ID))
	call("manifest", secret, ticket.Token, "", 403)
	call("status", secret, "", "", 403)
	call("status", secret, "", recovery, 200)
	f.api(t, "DELETE", path, "", 409)
	call("release", secret, "", recovery, 200)
	call("release", secret, "", recovery, 200)
	call("grant", secret, ticket.Token, recovery, 403)
	f.api(t, "DELETE", path, "", 204)
	f.api(t, "PUT", datasets+"/"+d+"/files", fileIDs(b), 204)
	f.api(t, "DELETE", datasets+"/"+d, "", 204)
	f.api(t, "DELETE", datasets+"/"+conflict, "", 204)
	f.api(t, "DELETE", "/files/"+a, "", 409)
	_, e = f.db.Exec(ctx, "UPDATE data_access SET expires_at=now() WHERE id=$1::text::uuid", second.ID)
	checkFile(t, e)
	q.ID = second.ID
	call("manifest", secret, second.Token, "", 403)
	checkFile(t, s.Sweep(ctx))
	f.api(t, "DELETE", "/files/"+a, "", 204)
}

const trusted = "docker.io/library/python@sha256:b47659d21a60135f52f162f9a9234784dcef99bdbaf6cd57c8486bfd0eddb29d"

type transfer struct {
	Ticket  delivery.Ticket
	Version string
	Reject  bool
}

func transferChild(t *testing.T) {
	var in transfer
	checkFile(t, json.NewDecoder(os.Stdin).Decode(&in))
	m, e := compute.Open(t.Context())
	checkFile(t, e)
	defer m.Close()
	key, e := m.Run(t.Context(), in.Ticket, rt.Spec{Image: trusted, Argv: []string{"python3", "/models/" + in.Version + "/src/main.py"}, Output: "answer"})
	if in.Reject {
		if e == nil {
			t.Fatal("unexpected execution")
		}
		if key != "" {
			if _, e := os.Lstat(filepath.Join(os.Getenv("COMPUTE_ROOT"), key, "started")); !os.IsNotExist(e) {
				t.Fatal("unauthorized start")
			}
			checkFile(t, m.Cleanup(key))
		}
		return
	}
	checkFile(t, e)
	f, e := m.OpenResult(key, "answer")
	checkFile(t, e)
	b, e := io.ReadAll(f)
	checkFile(t, e)
	checkFile(t, f.Close())
	if string(b) != "25" {
		t.Fatal("wrong result")
	}
	checkFile(t, m.Cleanup(key))
	if _, e = m.OpenResult(key, "answer"); e == nil {
		t.Fatal("cleanup failed")
	}
}

// TestAccessProcess 在不同进程中验证交付、计算、故障和恢复。
func TestAccessProcess(t *testing.T) {
	if os.Getenv("ACCESS_CHILD") == "1" {
		transferChild(t)
		return
	}
	if os.Getenv("TEST_COMPUTE") != "1" {
		t.Skip("set TEST_COMPUTE=1")
	}
	binary := filepath.Join(t.TempDir(), "compute")
	build := exec.Command("go", "build", "-o", binary, "../../../cmd/compute")
	if b, e := build.CombinedOutput(); e != nil {
		t.Fatalf("build: %s", b)
	}
	cases := []string{"normal", "corrupt", "deny", "lost-grant", "file", "create", "grant", "release", "running"}
	if os.Getenv("TEST_FILE_LARGE") != "" {
		cases = append(cases, "large-16777216", "large-268435456")
	}
	for _, fault := range cases {
		t.Run(fault, func(t *testing.T) {
			size, _ := strconv.ParseInt(strings.TrimPrefix(fault, "large-"), 10, 64)
			f := filesApp(t, func(c *config.File) { c.MaxSize = size + 4096; c.Quota = size + 8192; c.Timeout = 3 * time.Minute })
			a := f.upload(t, "3")
			d := f.dataset(t, a)
			m := f.model(t, managedBody)
			v := f.version(t, m, "1")
			p := m + "/versions/" + v
			code := fmt.Sprintf("x=int(open('/inputs/files/%s/a.dat').read());y=int(open('/inputs/datasets/%s/a.dat').read());z=int(open('/models/%s/config/n').read());open('/outputs/answer','w').write(str(x*y+z))", a, d, v)
			if fault == "running" {
				code += ";import time;time.sleep(120)"
			}
			for name, id := range map[string]string{"src/main.py": f.upload(t, code), "config/n": f.upload(t, "16")} {
				f.api(t, "POST", p+"/files", modelFile(id, name), 201)
			}
			f.api(t, "POST", p+"/publish", "", 200)
			s := access.Service{Pool: f.db, Files: f.service}
			files := []string{a}
			if size != 0 {
				files = append(files, largeUpload(t, f, size))
			}
			ticket, e := s.Issue(t.Context(), f.owner, access.Selection{Files: files, Datasets: []string{d}, Versions: []string{v}})
			checkFile(t, e)
			secret := rand.Text() + rand.Text()
			keyfile := filepath.Join(t.TempDir(), "service")
			checkFile(t, os.WriteFile(keyfile, []byte(secret), 0600))
			root := t.TempDir()
			checkFile(t, os.Chmod(root, 0700))
			var hit atomic.Bool
			reached := make(chan struct{}, 1)
			socket := "/var/run/docker.sock"
			if fault == "create" {
				socket = holdCreate(t, reached)
			}
			h := s.Handler(secret)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				op := filepath.Base(r.URL.Path)
				if fault == "corrupt" && op == "file" {
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, r)
					data := rec.Body.Bytes()
					if len(data) > 0 {
						data[0] ^= 1
					}
					w.Write(data)
					return
				}
				if fault == "deny" && op == "grant" {
					w.WriteHeader(403)
					return
				}
				if op == "grant" && (fault == "lost-grant" || fault == "grant") {
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, r)
					if rec.Code != 200 {
						w.WriteHeader(403)
						return
					}
					if fault == "lost-grant" {
						panic(http.ErrAbortHandler)
					}
				} else if op != fault || fault == "release" && hit.Swap(true) {
					h.ServeHTTP(w, r)
					return
				}
				io.Copy(io.Discard, r.Body)
				reached <- struct{}{}
				<-r.Context().Done()
			}))
			defer server.Close()
			t.Setenv("ACCESS_PORT", strings.Split(server.URL, ":")[2])
			t.Setenv("ACCESS_SECRET_FILE", keyfile)
			t.Setenv("COMPUTE_ROOT", root)
			t.Setenv("COMPUTE_TRUSTED", trusted)
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAccessProcess$")
			cmd.Env = []string{"ACCESS_CHILD=1", "COMPUTE_SOCKET=" + socket, "ACCESS_PORT=" + os.Getenv("ACCESS_PORT"), "ACCESS_SECRET_FILE=" + keyfile, "COMPUTE_ROOT=" + root, "COMPUTE_TRUSTED=" + trusted, "PATH=" + os.Getenv("PATH")}
			reject := fault == "corrupt" || fault == "deny"
			b, _ := json.Marshal(transfer{ticket, v, reject})
			cmd.Stdin = bytes.NewReader(b)
			var logs bytes.Buffer
			cmd.Stdout = &logs
			cmd.Stderr = &logs
			checkFile(t, cmd.Start())
			if reject || size > 0 || fault == "normal" || fault == "lost-grant" {
				stop := measureRSS(t, size, cmd.Process.Pid)
				if e = cmd.Wait(); e != nil {
					if strings.Contains(logs.String(), ticket.Token) || strings.Contains(logs.String(), secret) {
						t.Fatal("secret leaked")
					}
					t.Fatalf("child %v %s", e, logs.String())
				}
				stop()
			} else {
				if fault == "running" {
					waitUntil(t, ctx, func() bool {
						files, _ := filepath.Glob(root + "/*/outputs/answer")
						if len(files) != 1 {
							return false
						}
						b, _ := os.ReadFile(files[0])
						return string(b) == "25"
					})
					var id string
					checkFile(t, f.db.QueryRow(ctx, "SELECT container_id FROM data_access WHERE id=$1::text::uuid", ticket.ID).Scan(&id))
					inspect, e := exec.CommandContext(ctx, "docker", "inspect", "--type", "container", id).Output()
					checkFile(t, e)
					secrets := []string{secret, ticket.Token, ticket.Recovery()}
					for _, value := range secrets {
						if bytes.Contains(inspect, []byte(value)) {
							t.Error("container secret leak")
						}
					}
					for _, group := range []string{"inputs", "models", "outputs"} {
						dirs, _ := filepath.Glob(root + "/*/" + group)
						if len(dirs) != 1 {
							t.Error("missing mount")
							continue
						}
						checkFile(t, filepath.WalkDir(dirs[0], func(p string, entry os.DirEntry, err error) error {
							if err != nil || entry.IsDir() {
								return err
							}
							data, e := os.ReadFile(p)
							for _, value := range secrets {
								if bytes.Contains(data, []byte(value)) {
									t.Error("mount secret leak")
								}
							}
							return e
						}))
					}
				} else {
					select {
					case <-reached:
					case <-ctx.Done():
						t.Fatal("fault window missed")
					}
				}
				checkFile(t, cmd.Process.Kill())
				_ = cmd.Wait()
				f.assertDB(t, "SELECT EXISTS(SELECT FROM occupied_assets)")
				checkFile(t, s.Revoke(ctx, f.owner, ticket.ID))
				for range 2 {
					service := exec.CommandContext(ctx, binary)
					checkFile(t, service.Start())
					waitUntil(t, ctx, func() bool { files, _ := os.ReadDir(root + "/.access"); return len(files) == 0 })
					time.Sleep(100 * time.Millisecond)
					checkFile(t, service.Process.Signal(os.Interrupt))
					checkFile(t, service.Wait())
				}
				if fault == "release" || fault == "running" {
					files, _ := filepath.Glob(root + "/*/outputs/answer")
					if len(files) != 1 {
						t.Fatal("result missing")
					}
					b, e := os.ReadFile(files[0])
					checkFile(t, e)
					if string(b) != "25" {
						t.Fatal("lost output")
					}
				}
			}
			if strings.Contains(logs.String(), ticket.Recovery()) || strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), ticket.Token) {
				t.Fatal("secret leaked")
			}
			f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM occupied_assets)")
			f.api(t, "DELETE", "/files/"+a, "", 409)
			f.api(t, "DELETE", datasets+"/"+d, "", 204)
			f.api(t, "DELETE", "/files/"+a, "", 204)
		})
	}
}

func waitUntil(t *testing.T, ctx context.Context, ok func() bool) {
	t.Helper()
	for !ok() {
		select {
		case <-ctx.Done():
			t.Fatal("timeout")
		case <-time.After(40 * time.Millisecond):
		}
	}
}

// 让真实引擎完成创建，在完整 ID 返回调用方之前中止管理进程。
func holdCreate(t *testing.T, reached chan<- struct{}) string {
	socket := filepath.Join(t.TempDir(), "engine")
	l, e := net.Listen("unix", socket)
	checkFile(t, e)
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: "docker"})
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
	}}
	proxy.Transport = transport
	proxy.ModifyResponse = func(r *http.Response) error {
		if strings.HasSuffix(r.Request.URL.Path, "/containers/create") && r.StatusCode == 201 {
			reached <- struct{}{}
			select {
			case <-r.Request.Context().Done():
			case <-time.After(10 * time.Second):
			}
		}
		return nil
	}
	srv := &http.Server{Handler: proxy}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close(); transport.CloseIdleConnections() })
	return socket
}

func largeUpload(t *testing.T, f *fileFixture, size int64) string {
	r, w := io.Pipe()
	m := multipart.NewWriter(w)
	req, e := http.NewRequest("POST", f.base, r)
	checkFile(t, e)
	req.Header = f.headers.Clone()
	req.Header.Set("Content-Type", m.FormDataContentType())
	req.Header.Set("X-File-Size", fmt.Sprint(size))
	go func() {
		part, err := m.CreateFormFile("file", "large")
		if err == nil {
			_, err = io.CopyN(part, zeroReader{}, size)
		}
		w.CloseWithError(errors.Join(err, m.Close()))
	}()
	resp, e := f.client.Do(req)
	checkFile(t, e)
	defer resp.Body.Close()
	var item fileMeta
	checkFile(t, json.NewDecoder(resp.Body).Decode(&item))
	if resp.StatusCode != 201 || item.SizeBytes != size {
		t.Fatal("large upload failed")
	}
	return item.ID
}

func measureRSS(t *testing.T, size int64, pid int) func() {
	if size == 0 {
		return func() {}
	}
	done := make(chan struct{})
	result := make(chan [2]int64, 1)
	go func() {
		var peak [2]int64
		for {
			for i, p := range []int{os.Getpid(), pid} {
				b, e := os.ReadFile(fmt.Sprintf("/proc/%d/statm", p))
				if e != nil {
					continue
				}
				fields := strings.Fields(string(b))
				if len(fields) < 2 {
					continue
				}
				pages, _ := strconv.ParseInt(fields[1], 10, 64)
				peak[i] = max(peak[i], pages*int64(os.Getpagesize()))
			}
			select {
			case <-done:
				result <- peak
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	return func() { close(done); p := <-result; t.Logf("bytes=%d platformRSS=%d computeRSS=%d", size, p[0], p[1]) }
}

// TestAccessWriteRace 验证签发与资产修改互斥，项目引用不冻结组成。
func TestAccessWriteRace(t *testing.T) {
	for _, kind := range []string{"file", "dataset", "version", "model"} {
		t.Run(kind, func(t *testing.T) {
			f := filesApp(t, nil)
			s := access.Service{Pool: f.db, Files: f.service}
			a, b := f.upload(t, "a"), f.upload(t, "b")
			method, path, body := "DELETE", "/files/"+a, ""
			q := access.Selection{Files: []string{a}}
			switch kind {
			case "dataset":
				c := meta(t, f.post(t, "c", "c", "", "", 201)).ID
				old, newIDs := []string{a, c}, []string{b, meta(t, f.post(t, "d", "d", "", "", 201)).ID}
				d := f.dataset(t, old...)
				f.api(t, "POST", f.projectPath(t, "gee")+datasets, ref(d), 204)
				q = access.Selection{Datasets: []string{d}}
				method, path, body = "PUT", datasets+"/"+d+"/files", fileIDs(newIDs...)
			case "model", "version":
				m := f.model(t, managedBody)
				v := f.version(t, m, "local")
				path = m + "/versions/" + v
				f.api(t, "POST", path+"/files", modelFile(a, "abc"), 201)
				f.api(t, "POST", path+"/publish", "", 200)
				if kind == "model" {
					path = m
				}
				q = access.Selection{Versions: []string{v}}
			}
			start := make(chan struct{})
			done := make(chan error, 1)
			go func() { <-start; _, e := s.Issue(t.Context(), f.owner, q); done <- e }()
			close(start)
			r, e := projectRequest(f.client, method, f.app.server.URL+"/api/v1"+path, f.headers, body)
			checkFile(t, e)
			issue := <-done
			switch r.status {
			case 409:
				checkFile(t, issue)
			case 204:
				if kind == "dataset" {
					checkFile(t, issue)

				} else if issue == nil {
					t.Fatal("deleted asset authorized")
				}
			default:
				t.Fatal(r.status)
			}
			if kind == "dataset" {
				f.assertDB(t, `SELECT count(*)=2 AND count(DISTINCT file_id)=2 AND
 bool_and(file_id IN (SELECT file_id FROM dataset_files)) FROM occupied_assets`)
				expected := a
				if r.status == 204 {
					expected = b
				}
				f.assertDB(t, "SELECT EXISTS(SELECT FROM occupied_assets WHERE file_id=$1::text::uuid)", expected)
			}
		})
	}
}

// TestAccessGrantRace 验证执行许可与撤销、到期和释放的竞争。
func TestAccessGrantRace(t *testing.T) {
	f := filesApp(t, nil)
	s := access.Service{Pool: f.db, Files: f.service}
	a := f.upload(t, "a")
	secret := rand.Text() + rand.Text()
	handler := s.Handler(secret)
	for _, mode := range []string{"revoke", "expire", "delayed-claim", "release"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			ticket, e := s.Issue(ctx, f.owner, access.Selection{Files: []string{a}})
			checkFile(t, e)
			q := delivery.Request{ID: ticket.ID, Key: strings.ToLower(rand.Text()), Container: strings.Repeat("a", 64)}
			b, _ := json.Marshal(q)
			call := func(op string) int {
				r := httptest.NewRequest("POST", "/internal/access/"+op, bytes.NewReader(b))
				r.Header.Set("X-Service-Key", secret)
				r.Header.Set("X-Recovery", ticket.Recovery())
				r.Header.Set("X-Access-Token", ticket.Token)
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				return w.Code
			}
			if mode == "delayed-claim" {
				if call("abandon") != 200 || call("claim") != 403 || call("grant") != 403 {
					t.Fatal("late claim accepted")
				}
				return
			}
			if call("claim") != 200 {
				t.Fatal("claim")
			}
			done := make(chan int, 1)
			if mode == "release" {
				if call("grant") != 200 {
					t.Fatal("grant")
				}
				go func() { done <- call("release") }()
				if call("release") != 200 || <-done != 200 || call("grant") != 403 {
					t.Fatal("release conflict")
				}
				return
			}
			go func() { done <- call("grant") }()
			if mode == "expire" {
				_, e = f.db.Exec(ctx, "UPDATE data_access SET expires_at=clock_timestamp() WHERE id=$1::text::uuid", ticket.ID)
				checkFile(t, e)
				checkFile(t, s.Sweep(ctx))
			} else {
				checkFile(t, s.Revoke(ctx, f.owner, ticket.ID))
			}
			status := <-done
			f.assertDB(t, "SELECT state<>'RELEASED' AND (state='GRANTED')=$2 FROM data_access WHERE id=$1::text::uuid", ticket.ID, status == 200)
			if status != 200 && call("grant") != 403 {
				t.Fatal("late grant")
			}
			if call("release") != 200 || call("grant") != 403 {
				t.Fatal("termination")
			}
		})
	}
}

// TestAccessOpen 在读取第一块前撤销未认领授权，验证连接归还、旧流可读和新读拒绝。
func TestAccessOpen(t *testing.T) {
	f := filesApp(t, nil)
	id := f.upload(t, "abc")
	s := access.Service{Pool: f.db, Files: f.service}
	ticket, err := s.Issue(t.Context(), f.owner, access.Selection{Files: []string{id}})
	checkFile(t, err)
	secret := rand.Text() + rand.Text()
	handler := s.Handler(secret)
	read := func() *httptest.ResponseRecorder {
		body, _ := json.Marshal(delivery.Request{ID: ticket.ID, File: id})
		r := httptest.NewRequest("POST", "/internal/access/file", bytes.NewReader(body))
		r.Header.Set("X-Service-Key", secret)
		r.Header.Set("X-Access-Token", ticket.Token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	f.exec(t, "UPDATE files SET status='DELETING'")
	if read().Code != 403 {
		t.Fatal("non-ready read")
	}
	f.exec(t, "UPDATE files SET status='READY',size_bytes=2")
	if read().Code != 503 {
		t.Fatal("wrong size")
	}
	f.exec(t, "UPDATE files SET size_bytes=3")
	key := f.key(t, id)
	checkFile(t, f.objects.Delete(t.Context(), key))
	if read().Code != 503 {
		t.Fatal("missing object")
	}
	_, err = f.objects.Put(t.Context(), key, strings.NewReader("abc"))
	checkFile(t, err)
	f.objects.readStarted = make(chan struct{})
	f.objects.resumeRead = make(chan struct{})
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- read() }()
	select {
	case <-f.objects.readStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("stream not started")
	}
	if f.db.Stat().AcquiredConns() != 0 {
		t.Fatal("stream holds connection")
	}
	checkFile(t, s.Revoke(t.Context(), f.owner, ticket.ID))
	if read().Code != 403 {
		t.Fatal("read after release")
	}
	f.send(t, "DELETE", "/"+id, "", 204)
	close(f.objects.resumeRead)
	if w := <-done; w.Code != 200 || w.Body.String() != "abc" {
		t.Fatal("in-flight stream lost")
	}
}

// TestAccessDisconnect 用真实 HTTP 断开慢读，确认连接和已打开的文件描述符均归还。
func TestAccessDisconnect(t *testing.T) {
	f := filesApp(t, nil)
	id := f.upload(t, "abc")
	key := f.key(t, id)
	s := access.Service{Pool: f.db, Files: f.service}
	ticket, err := s.Issue(t.Context(), f.owner, access.Selection{Files: []string{id}})
	checkFile(t, err)
	secret := rand.Text() + rand.Text()
	srv := httptest.NewServer(s.Handler(secret))
	defer srv.Close()
	f.objects.readStarted = make(chan struct{})
	f.objects.resumeRead = make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	body, _ := json.Marshal(delivery.Request{ID: ticket.ID, File: id})
	req, err := http.NewRequestWithContext(ctx, "POST", srv.URL+"/internal/access/file", bytes.NewReader(body))
	checkFile(t, err)
	req.Header.Set("X-Service-Key", secret)
	req.Header.Set("X-Access-Token", ticket.Token)
	done := make(chan error, 1)
	go func() {
		resp, e := srv.Client().Do(req)
		if e == nil {
			resp.Body.Close()
		}
		done <- e
	}()
	select {
	case <-f.objects.readStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("stream not started")
	}
	cancel()
	if !errors.Is(<-done, context.Canceled) {
		t.Error("client did not cancel")
	}
	close(f.objects.resumeRead)
	srv.Close()
	if f.db.Stat().AcquiredConns() != 0 {
		t.Fatal("connection leaked")
	}
	entries, err := os.ReadDir("/proc/self/fd")
	checkFile(t, err)
	for _, entry := range entries {
		target, e := os.Readlink("/proc/self/fd/" + entry.Name())
		if e == nil && filepath.Base(target) == key {
			t.Fatal("object descriptor leaked")
		}
	}
}
