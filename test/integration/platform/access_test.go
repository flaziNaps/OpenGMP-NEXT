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
	"runtime"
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
	f.api(t, "DELETE", path, "", 204)
	f.api(t, "DELETE", m, "", 204)
	f.api(t, "PUT", datasets+"/"+d+"/files", fileIDs(b), 204)
	fresh, e := s.Issue(ctx, f.owner, access.Selection{Datasets: []string{d}})
	checkFile(t, e)
	f.assertDB(t, "SELECT count(*)=1 AND bool_and(file_id=$2::text::uuid) FROM access_entries WHERE access_id=$1::text::uuid", fresh.ID, b)
	f.api(t, "PATCH", "/files/"+a, `{"name":"rename"}`, 200)
	p := f.projectPath(t, "gee")
	f.api(t, "POST", p+datasets, ref(d), 204)
	f.api(t, "DELETE", p, "", 204)
	secret := rand.Text() + rand.Text()
	h := s.Handler(secret)
	q := delivery.Request{ID: ticket.ID}
	call := func(op, key, token string, want int) string {
		body, _ := json.Marshal(q)
		r := httptest.NewRequest("POST", "/internal/access/"+op, bytes.NewReader(body))
		r.Header.Set("X-Service-Key", key)
		r.Header.Set("X-Access-Token", token)

		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s status %d expected %d", op, w.Code, want)
		}
		return w.Body.String()
	}
	for _, op := range []string{"issue", "claim", "grant", "status", "release", "abandon"} {
		call(op, secret, ticket.Token, 404)
	}
	call("manifest", secret, "", 403)
	q = delivery.Request{ID: fresh.ID, File: b}
	if call("file", secret, fresh.Token, 200) != "4" {
		t.Fatal("replacement bytes")
	}
	checkFile(t, s.Revoke(ctx, f.owner, fresh.ID))
	q = delivery.Request{ID: ticket.ID}
	call("manifest", "", ticket.Token, 403)
	call("manifest", secret, second.Token, 403)
	body := call("manifest", secret, ticket.Token, 200)
	if strings.Contains(body, "rename") || strings.Contains(body, "storage") || strings.Count(body, a) < 3 {
		t.Fatal("manifest drift")
	}
	q.File = b
	call("file", secret, ticket.Token, 403)
	q.File = a
	if call("file", secret, ticket.Token, 200) != "3" {
		t.Fatal("content")
	}
	q.File = ""
	call("finish", secret, "", 403)
	call("finish", secret, second.Token, 403)
	call("finish", secret, ticket.Token, 204)
	call("finish", secret, ticket.Token, 204)
	call("manifest", secret, ticket.Token, 403)
	if e = s.Revoke(ctx, other, ticket.ID); e == nil {
		t.Fatal("foreign revoke")
	}
	f.api(t, "DELETE", datasets+"/"+d, "", 204)
	f.api(t, "DELETE", datasets+"/"+conflict, "", 204)
	f.api(t, "DELETE", "/files/"+a, "", 409)
	_, e = f.db.Exec(ctx, "UPDATE data_access SET expires_at=now() WHERE id=$1::text::uuid", second.ID)
	checkFile(t, e)
	q.ID = second.ID
	call("manifest", secret, second.Token, 403)
	f.api(t, "DELETE", "/files/"+a, "", 204)
	checkFile(t, s.Sweep(ctx))
}

const trusted = "docker.io/library/python@sha256:b47659d21a60135f52f162f9a9234784dcef99bdbaf6cd57c8486bfd0eddb29d"

type transfer struct {
	Ticket  delivery.Ticket
	Version string
	Reject  bool
	Timeout bool
}

// 首次等待模拟 Docker 连接关闭，清退仍操作真实容器。
type waitFailure struct {
	rt.Runtime
	mode   string
	cancel context.CancelFunc
	waited bool
}

func (w *waitFailure) Wait(ctx context.Context, key string) (rt.State, error) {
	if w.waited {
		return w.Runtime.Wait(ctx, key)
	}
	w.waited = true
	switch w.mode {
	case "deadline":
		<-ctx.Done()
	case "cancel":
		w.cancel()
	case "success":
		return w.Runtime.Wait(ctx, key)
	}
	return rt.State{}, errors.Join(net.ErrClosed, rt.ErrUnknown)
}

func (w *waitFailure) Inspect(ctx context.Context, key string) (rt.State, error) {
	// 在清退开始后才取消，验证此前的结果不受影响。
	w.cancel()
	return w.Runtime.Inspect(ctx, key)
}

func transferChild(t *testing.T) {
	var in transfer
	checkFile(t, json.NewDecoder(os.Stdin).Decode(&in))
	m, e := compute.Open(t.Context())
	checkFile(t, e)
	defer m.Close()
	var start, end runtime.MemStats
	runtime.ReadMemStats(&start)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	mode := os.Getenv("WAIT_FAILURE")
	if mode != "" {
		m.Local = &waitFailure{Runtime: m.Local, mode: mode, cancel: cancel}
	}
	key, e := m.Run(ctx, in.Ticket, rt.Spec{Image: trusted, Argv: []string{"python3", "/inputs/models/" + in.Version + "/src/main.py"}, Output: "answer"})
	runtime.ReadMemStats(&end)
	fmt.Println("computeAlloc", end.TotalAlloc-start.TotalAlloc)
	if mode != "" {
		if key == "" || errors.Is(e, context.DeadlineExceeded) != (mode == "deadline") || errors.Is(e, context.Canceled) != (mode == "cancel") || errors.Is(e, net.ErrClosed) != (mode != "success") || errors.Is(e, rt.ErrUnknown) != (mode != "success") || (e == nil) != (mode == "success") {
			t.Fatal(key, e)
		}
		checkFile(t, m.Local.Cleanup(key))
		return
	}
	if in.Timeout {
		if !errors.Is(e, context.DeadlineExceeded) || key == "" {
			t.Fatal(e)
		}
		checkFile(t, m.Local.Cleanup(key))
		return
	}
	if in.Reject {
		if e == nil {
			t.Fatal("unexpected execution")
		}
		if key != "" {
			if _, e := os.Lstat(filepath.Join(os.Getenv("COMPUTE_ROOT"), key, "started")); !os.IsNotExist(e) {
				t.Fatal("unauthorized start")
			}
			checkFile(t, m.Local.Cleanup(key))
		}
		return
	}
	checkFile(t, e)
	f, e := m.Local.OpenResult(key, "answer")
	checkFile(t, e)
	b, e := io.ReadAll(f)
	checkFile(t, e)
	checkFile(t, f.Close())
	if string(b) != "25" {
		t.Fatal("wrong result")
	}
	probe := rt.Spec{Image: trusted, Argv: []string{"true"}, Output: "probe", Inputs: map[string]rt.Source{"empty": rt.Bytes(nil)}}
	if os.Getenv("COMPUTE_STAGE_TOTAL_FILES") == "12" {
		if _, e := m.Local.Prepare(t.Context(), probe); !errors.Is(e, rt.ErrBudget) {
			t.Fatal("Remove refunded inputs", e)
		}
	}
	checkFile(t, m.Local.Cleanup(key))
	if os.Getenv("COMPUTE_STAGE_TOTAL_FILES") == "12" {
		p, e := m.Local.Prepare(t.Context(), probe)
		checkFile(t, e)
		checkFile(t, m.Local.Cleanup(p.Key()))
	}
	if _, e = m.Local.OpenResult(key, "answer"); e == nil {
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
	cases := []string{"normal", "empty", "short", "long", "duplicate", "missing-size", "partial", "no-space", "offline-finish", "corrupt", "deny", "lost-finish", "file", "create", "finish", "running", "revoke-last", "timeout", "wait-deadline", "wait-cancel", "wait-engine", "wait-success"}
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
			code := fmt.Sprintf("x=int(open('/inputs/files/%s/a.dat').read());y=int(open('/inputs/datasets/%s/a.dat').read());z=int(open('/inputs/models/%s/config/n').read());open('/outputs/answer','w').write(str(x*y+z))", a, d, v)
			if fault == "normal" {
				code = "import time\np='/outputs/answer'\nopen(p,'w').write('ready')\nwhile open(p).read()!='go': time.sleep(.02)\n" + code
			}
			if fault == "running" || fault == "timeout" {
				code += ";import time;time.sleep(120)"
			}
			for name, id := range map[string]string{"src/main.py": f.upload(t, code), "config/n": f.upload(t, "16")} {
				f.api(t, "POST", p+"/files", modelFile(id, name), 201)
			}
			f.api(t, "POST", p+"/publish", "", 200)
			s := access.Service{Pool: f.db, Files: f.service}
			files := []string{a}
			if fault == "empty" {
				files = append(files, f.upload(t, ""))
			}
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
			var reads, finishes atomic.Int32
			resume := make(chan struct{})
			reached := make(chan struct{}, 1)
			socket := "/var/run/docker.sock"
			if fault == "create" {
				socket = holdCreate(t, reached)
			}
			h := s.Handler(secret)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				op := filepath.Base(r.URL.Path)
				if op == "manifest" && (fault == "duplicate" || fault == "missing-size") {
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, r)
					var reply delivery.Reply
					if json.Unmarshal(rec.Body.Bytes(), &reply) != nil || len(reply.Entries) != 4 {
						t.Error("manifest")
						return
					}
					if fault == "duplicate" {
						reply.Entries = append(reply.Entries, reply.Entries[0])
						json.NewEncoder(w).Encode(reply)
					} else {
						w.Write(bytes.Replace(rec.Body.Bytes(), []byte(`"size":1,`), nil, 1))
					}
					return
				}
				if op == "file" && (fault == "duplicate" || fault == "missing-size" || fault == "no-space") {
					t.Error("read before admission")
				}
				if op == "finish" && fault == "offline-finish" {
					finishes.Add(1)
					w.WriteHeader(503)
					return
				}
				if op == "file" && fault == "partial" && reads.Add(1) == 2 {
					if e := s.Revoke(r.Context(), f.owner, ticket.ID); e != nil {
						t.Error(e)
					}
				}
				if (fault == "short" || fault == "long" || fault == "corrupt") && op == "file" {
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, r)
					data := rec.Body.Bytes()
					if fault == "short" {
						data = data[:len(data)-1]
					} else if fault == "long" {
						data = append(data, 0)
					} else if len(data) > 0 {
						data[0] ^= 1
					}
					w.Write(data)
					return
				}
				if fault == "deny" && op == "file" {
					w.WriteHeader(403)
					return
				}
				if op == "finish" && fault == "lost-finish" && finishes.Add(1) == 1 {
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, r)
					if rec.Code != 204 {
						t.Error("close not committed")
					}
					panic(http.ErrAbortHandler)
				}
				if op == "file" && (fault == "normal" || fault == "revoke-last") && reads.Add(1) == 4 {
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, r)
					reached <- struct{}{}
					select {
					case <-resume:
					case <-r.Context().Done():
						return
					}
					w.WriteHeader(rec.Code)
					w.Write(rec.Body.Bytes())
					return
				}
				if op != fault {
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
			if fault == "normal" {
				cmd.Env = append(cmd.Env, "COMPUTE_STAGE_TOTAL_FILES=12")
			}
			reject := false
			switch fault {
			case "short", "long", "corrupt", "deny", "partial", "duplicate", "missing-size", "no-space":
				reject = true
			}
			if fault == "no-space" {
				cmd.Env = append(cmd.Env, "COMPUTE_STAGE_FREE_BYTES=9223372036854775807")
			}
			if mode, ok := strings.CutPrefix(fault, "wait-"); ok {
				cmd.Env = append(cmd.Env, "WAIT_FAILURE="+mode)
			}
			if fault == "timeout" || fault == "wait-deadline" {
				cmd.Env = append(cmd.Env, "COMPUTE_TIMEOUT=2s")
			}
			b, _ := json.Marshal(transfer{ticket, v, reject, fault == "timeout"})
			cmd.Stdin = bytes.NewReader(b)
			var logs bytes.Buffer
			cmd.Stdout = &logs
			cmd.Stderr = &logs
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			checkFile(t, cmd.Start())
			if fault == "normal" || fault == "revoke-last" {
				select {
				case <-reached:
				case <-ctx.Done():
					t.Fatal("last file not reached")
				}
				f.api(t, "DELETE", datasets+"/"+d, "", 204)
				f.api(t, "DELETE", "/files/"+a, "", 409)
				if fault == "revoke-last" {
					checkFile(t, s.Revoke(ctx, f.owner, ticket.ID))
				}
				close(resume)
				if fault == "normal" {
					var answer string
					waitUntil(t, ctx, func() bool {
						paths, _ := filepath.Glob(root + "/*/outputs/answer")
						if len(paths) != 1 {
							return false
						}
						answer = paths[0]
						b, _ := os.ReadFile(answer)
						return string(b) == "ready"
					})
					f.assertDB(t, "SELECT closed_at IS NOT NULL FROM data_access")
					req := httptest.NewRequest("POST", "/internal/access/file", strings.NewReader(fmt.Sprintf(`{"id":"%s","file_id":"%s"}`, ticket.ID, a)))
					req.Header.Set("X-Service-Key", secret)
					req.Header.Set("X-Access-Token", ticket.Token)
					w := httptest.NewRecorder()
					h.ServeHTTP(w, req)
					if w.Code != 403 {
						t.Fatal("new read after close")
					}
					f.api(t, "DELETE", "/files/"+a, "", 204)
					checkFile(t, os.WriteFile(answer, []byte("go"), 0600))
				}
			}

			if strings.HasPrefix(fault, "wait-") || reject || size > 0 || fault == "empty" || fault == "offline-finish" || fault == "normal" || fault == "lost-finish" || fault == "revoke-last" || fault == "timeout" {
				stop := measureRSS(t, size, cmd.Process.Pid)
				if e = cmd.Wait(); e != nil {
					if strings.Contains(logs.String(), ticket.Token) || strings.Contains(logs.String(), secret) {
						t.Fatal("secret leaked")
					}
					t.Fatalf("child %v %s", e, logs.String())
				}
				stop()
				if reject {
					if paths, _ := filepath.Glob(root + "/[a-z2-7]*"); len(paths) != 0 {
						t.Fatal("failed input retained")
					}
				}
				if fault == "offline-finish" {
					if finishes.Load() != 3 || !strings.Contains(logs.String(), "交付关闭未确认") {
						t.Fatal("missing retry evidence")
					}
					f.assertDB(t, "SELECT closed_at IS NULL FROM data_access")
					f.exec(t, "UPDATE data_access SET expires_at=clock_timestamp()")
				}
				if fault == "lost-finish" && finishes.Load() != 2 {
					t.Fatal("finish retry count")
				}
				if size > 0 {
					runtime.ReadMemStats(&after)
					t.Log("platformAlloc", after.TotalAlloc-before.TotalAlloc, logs.String())
				}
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
					ids, _ := filepath.Glob(root + "/*/ready")
					if len(ids) != 1 {
						t.Fatal("no identity")
					}
					data, e := os.ReadFile(ids[0])
					checkFile(t, e)
					id := string(data)
					inspect, e := exec.CommandContext(ctx, "docker", "inspect", "--type", "container", id).Output()
					checkFile(t, e)
					secrets := []string{secret, ticket.Token}
					for _, value := range secrets {
						if bytes.Contains(inspect, []byte(value)) {
							t.Error("container secret leak")
						}
					}
					for _, group := range []string{"inputs", "outputs"} {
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
				if fault == "file" || fault == "finish" {
					f.assertDB(t, "SELECT closed_at IS NULL FROM data_access")
					f.exec(t, "UPDATE data_access SET expires_at=clock_timestamp()")
				} else {
					f.assertDB(t, "SELECT closed_at IS NOT NULL FROM data_access")
				}
				keys, _ := filepath.Glob(root + "/[a-z2-7]*")
				var k string
				if fault == "file" {
					if len(keys) != 0 {
						t.Fatal("输入尚未完成就发布", keys)
					}
					tmp, e := filepath.Glob(root + "/.prepare-*")
					if e != nil || len(tmp) != 1 {
						t.Fatal(tmp, e)
					}
				} else {
					if len(keys) != 1 {
						t.Fatal(keys)
					}
					k = filepath.Base(keys[0])
				}
				for range 2 {
					runner, e := compute.Open(ctx)
					checkFile(t, e)
					if fault == "file" {
						keys, e := runner.Local.PreparedKeys()
						checkFile(t, e)
						entries, e := os.ReadDir(root)
						checkFile(t, e)
						if len(keys) != 0 || len(entries) != 1 || entries[0].Name() != ".runtime-local" {
							t.Fatal(keys, entries)
						}
					} else if fault == "finish" {
						checkFile(t, runner.Local.Cleanup(k))
					} else {
						if fault == "create" && runner.Local.Start(ctx, k) == nil {
							t.Fatal("uncertain candidate started")
						}
						checkFile(t, compute.Retire(ctx, runner.Local, k))
					}
					checkFile(t, runner.Close())
				}
				if fault == "running" {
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
			if strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), ticket.Token) {
				t.Fatal("secret leaked")
			}
			f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM data_access WHERE closed_at IS NULL AND expires_at>clock_timestamp())")
			if fault == "normal" {
				return
			}
			if fault != "revoke-last" {
				f.api(t, "DELETE", "/files/"+a, "", 409)
				f.api(t, "DELETE", datasets+"/"+d, "", 204)
			}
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
				if p == 0 {
					continue
				}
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
	return func() {
		close(done)
		p := <-result
		if pid == 0 {
			t.Logf("bytes=%d platformRSS=%d", size, p[0])
			return
		}
		t.Logf("bytes=%d platformRSS=%d computeRSS=%d", size, p[0], p[1])
	}
}

// TestAccessWriteRace 验证签发与资产修改互斥，项目引用不冻结组成。
func TestAccessWriteRace(t *testing.T) {
	for _, kind := range []string{"file", "dataset", "dataset-delete", "version", "model"} {
		t.Run(kind, func(t *testing.T) {
			f := filesApp(t, nil)
			s := access.Service{Pool: f.db, Files: f.service}
			a, b := f.upload(t, "a"), f.upload(t, "b")
			var old, newIDs []string
			method, path, body := "DELETE", "/files/"+a, ""
			q := access.Selection{Files: []string{a}}
			switch kind {
			case "dataset-delete":
				d := f.dataset(t, a)
				q = access.Selection{Datasets: []string{d}}
				path = datasets + "/" + d
			case "dataset":
				c := meta(t, f.post(t, "c", "c", "", "", 201)).ID
				old, newIDs = []string{a, c}, []string{b, meta(t, f.post(t, "d", "d", "", "", 201)).ID}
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
				if kind != "file" {
					t.Fatal("asset blocked")
				}
				checkFile(t, issue)
			case 204:
				if kind == "dataset" {
					checkFile(t, issue)
				} else if kind == "file" && issue == nil {
					t.Fatal("deleted asset authorized")
				}
			default:
				t.Fatal(r.status)
			}
			if kind == "dataset" {
				f.assertDB(t, `SELECT count(*)=2 AND count(DISTINCT file_id)=2 AND
 (bool_and(file_id=ANY($1::text[]::uuid[])) OR bool_and(file_id=ANY($2::text[]::uuid[]))) FROM access_entries`, old, newIDs)
			}
		})
	}
}

// TestAccessFinishRace 验证关闭、撤销和到期的竞争。
func TestAccessFinishRace(t *testing.T) {
	f := filesApp(t, nil)
	s := access.Service{Pool: f.db, Files: f.service}
	a := f.upload(t, "a")
	secret := rand.Text() + rand.Text()
	handler := s.Handler(secret)
	for _, mode := range []string{"revoke", "expire", "repeat"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			ticket, e := s.Issue(ctx, f.owner, access.Selection{Files: []string{a}})
			checkFile(t, e)
			q := delivery.Request{ID: ticket.ID}
			b, _ := json.Marshal(q)
			call := func(op string) int {
				r := httptest.NewRequest("POST", "/internal/access/"+op, bytes.NewReader(b))
				r.Header.Set("X-Service-Key", secret)
				r.Header.Set("X-Access-Token", ticket.Token)
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				return w.Code
			}
			done := make(chan int, 1)
			go func() { done <- call("finish") }()
			switch mode {
			case "repeat":
				if call("finish") != 204 {
					t.Fatal("concurrent close")
				}
			case "revoke":
				checkFile(t, s.Revoke(ctx, f.owner, ticket.ID))
			case "expire":
				f.exec(t, "UPDATE data_access SET expires_at=clock_timestamp()")
			}
			if <-done != 204 || call("finish") != 204 || call("manifest") != 403 {
				t.Fatal("close race")
			}
			f.exec(t, "UPDATE data_access SET closed_at=now()-interval '2 days'")
			checkFile(t, s.Sweep(ctx))
			if call("finish") != 403 {
				t.Fatal("expired history")
			}

		})
	}
}

// TestAccessOpen 在读取第一块前撤销授权，验证连接归还、旧流可读和新读拒绝。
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

// TestRunnerSlots 用同一实例的四个真实容器检查并发上限和取消后回收。
func TestRunnerSlots(t *testing.T) {
	if os.Getenv("TEST_COMPUTE") != "1" {
		t.Skip("set TEST_COMPUTE=1")
	}
	f := filesApp(t, nil)
	s := access.Service{Pool: f.db, Files: f.service}
	a := f.upload(t, "a")
	secret := rand.Text() + rand.Text()
	h := s.Handler(secret)
	interrupted, interrupt := context.WithCancel(t.Context())
	defer interrupt()
	var cancelFile atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/internal/access/file" && cancelFile.CompareAndSwap(true, false) {
			interrupt()
			return
		}
		h.ServeHTTP(w, req)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "service")
	checkFile(t, os.WriteFile(path, []byte(secret), 0600))
	root := t.TempDir()
	checkFile(t, os.Chmod(root, 0700))
	t.Setenv("ACCESS_SECRET_FILE", path)
	t.Setenv("ACCESS_PORT", strings.Split(server.URL, ":")[2])
	t.Setenv("COMPUTE_ROOT", root)
	t.Setenv("COMPUTE_TRUSTED", trusted)
	ctx, stop := context.WithTimeout(t.Context(), 40*time.Second)
	defer stop()
	r, e := compute.Open(ctx)
	checkFile(t, e)
	defer r.Close()
	issue := func() delivery.Ticket {
		ticket, e := s.Issue(ctx, f.owner, access.Selection{Files: []string{a}})
		checkFile(t, e)
		return ticket
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	spec := rt.Spec{Image: trusted, Argv: []string{"python3", "-c", "import time;open('/outputs/y','w').write('alive');time.sleep(60)"}, Output: "y"}
	type outcome struct {
		key string
		err error
	}
	cancelFile.Store(true)
	if k, e := r.Run(interrupted, issue(), spec); k != "" || e == nil {
		t.Fatal("canceled transfer started", k, e)
	}
	f.assertDB(t, "SELECT closed_at IS NOT NULL FROM data_access")
	done := make(chan outcome, 4)
	for range 4 {
		ticket := issue()
		go func() { k, e := r.Run(run, ticket, spec); done <- outcome{k, e} }()
	}
	waitUntil(t, ctx, func() bool {
		paths, _ := filepath.Glob(root + "/*/outputs/y")
		for _, p := range paths {
			b, _ := os.ReadFile(p)
			if string(b) != "alive" {
				return false
			}
		}
		return len(paths) == 4
	})
	if _, e = r.Run(ctx, issue(), spec); !errors.Is(e, rt.ErrBusy) {
		t.Error(e)
	}
	f.assertDB(t, "SELECT count(*)=6 AND bool_and(closed_at IS NOT NULL) FROM data_access")
	cancel()
	for range 4 {
		res := <-done
		if !errors.Is(res.err, context.Canceled) {
			t.Error(res.err)
		}
		checkFile(t, r.Local.Cleanup(res.key))
	}
	states, e := r.Local.List(ctx)
	if e != nil || len(states) > 0 {
		t.Fatal(states, e)
	}
}

// TestAccessMembership 检查混合成员不能被过滤成部分清单，旧外部版本只交付已有本地文件。
func TestAccessMembership(t *testing.T) {
	f := filesApp(t, nil)
	ctx := t.Context()
	s := access.Service{Pool: f.db, Files: f.service}
	a := f.upload(t, "a")
	b := meta(t, f.post(t, "b", "b", "", "", 201)).ID
	d := f.dataset(t, a, b)
	_, v := f.legacyVersion(t)
	f.exec(t, "INSERT INTO model_version_files(model_version_id,file_id,path) VALUES($1::text::uuid,$2::text::uuid,'dir/local')", v, a)
	q := access.Selection{Datasets: []string{d}, Versions: []string{v}}
	deny := func() {
		t.Helper()
		if _, e := s.Issue(ctx, f.owner, q); e == nil {
			t.Fatal("incomplete selection accepted")
		}
		f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM data_access)")
	}
	f.exec(t, "UPDATE files SET status='DELETING' WHERE id=$1::text::uuid", b)
	deny()
	f.exec(t, "UPDATE files SET status='READY' WHERE id=$1::text::uuid", b)
	s.TicketMaxBytes = 2
	deny()
	s.TicketMaxBytes = 3
	f.exec(t, "UPDATE model_version_files SET path='dir/%2e'")
	deny()
	f.exec(t, "UPDATE model_version_files SET path='dir/local'")
	f.exec(t, "UPDATE users SET status='disabled' WHERE id=$1::text::uuid", f.owner)
	deny()
	f.exec(t, "UPDATE users SET status='active' WHERE id=$1::text::uuid", f.owner)
	ticket, e := s.Issue(ctx, f.owner, q)
	checkFile(t, e)
	f.assertDB(t, "SELECT count(*)=3 AND bool_or(path=$1) FROM access_entries", "models/"+v+"/dir/local")
	checkFile(t, s.Revoke(ctx, f.owner, ticket.ID))
	f.api(t, "DELETE", datasets+"/"+d, "", 204)
	f.api(t, "DELETE", "/files/"+a, "", 409)
}

// TestTicketCopies 仅合成元数据，检查同一文件的多份目标和整数边界。
func TestTicketCopies(t *testing.T) {
	f := filesApp(t, nil)
	a := f.upload(t, "")
	s := access.Service{Pool: f.db, Files: f.service}
	q := access.Selection{Files: []string{a}, Datasets: []string{f.dataset(t, a)}}
	for _, tc := range []struct {
		size, limit int64
		ok          bool
	}{{0, 1, true}, {2, 3, false}, {2, 4, true}, {1 << 62, 1<<63 - 1, false}} {
		f.exec(t, "UPDATE files SET size_bytes=$1", tc.size)
		s.TicketMaxBytes = tc.limit
		ticket, e := s.Issue(t.Context(), f.owner, q)
		if (e == nil) != tc.ok {
			t.Fatal(tc, e)
		}
		if tc.ok {
			checkFile(t, s.Revoke(t.Context(), f.owner, ticket.ID))
		}
		f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM data_access WHERE closed_at IS NULL)")
	}
	t.Setenv("ACCESS_TICKET_MAX_BYTES", "1")
	s.TicketMaxBytes = 0
	f.exec(t, "UPDATE files SET size_bytes=1")
	if _, e := s.Issue(t.Context(), f.owner, q); e == nil {
		t.Fatal("zero service bypass")
	}
}

// TestDeliveryBudget 在真实回环链路核对写盘前的预算，合成大清单只探测首次打开。
func TestDeliveryBudget(t *testing.T) {
	if os.Getenv("TEST_COMPUTE") != "1" {
		t.Skip("set TEST_COMPUTE=1")
	}
	for _, tc := range []struct {
		name          string
		platform, run int64
		reads         int32
	}{
		{"platform", 1, 8194, 0},
		{"manifest", 2, 1, 0},
		{"directories", 2, 8193, 0},
		{"exact", 2, 8194, 1},
		{"metadata", 5_600_000_000, 5_600_000_000 + 8*4096, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := filesApp(t, func(c *config.File) { c.MaxSize = 800000000; c.Quota = 10000000000 })
			ctx := t.Context()
			a := f.upload(t, "12")
			q := access.Selection{Files: []string{a}}
			s := access.Service{Pool: f.db, Files: f.service}
			large := tc.name == "metadata"
			if large {
				q.Files = nil
				for range 7 {
					q.Datasets = append(q.Datasets, f.dataset(t, a))
				}
				f.exec(t, "UPDATE files SET size_bytes=800000000")
				if _, e := s.Issue(ctx, f.owner, q); e == nil {
					t.Fatal("default accepted")
				}
				f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM data_access)")
			}
			t.Setenv("ACCESS_TICKET_MAX_BYTES", fmt.Sprint(tc.platform))
			cfg, e := config.LoadTicketMaxBytes()
			checkFile(t, e)
			s.TicketMaxBytes = cfg
			ticket, e := s.Issue(ctx, f.owner, q)
			if tc.name == "platform" {
				if e == nil {
					t.Fatal("issued")
				}
				f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM data_access)")
				return
			}
			checkFile(t, e)
			if large {
				f.assertDB(t, "SELECT count(*)=7 AND sum(size_bytes)=5600000000 FROM access_entries")
			}
			secret := rand.Text() + rand.Text()
			h := s.Handler(secret)
			var reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/internal/access/file" {
					reads.Add(1)
					if large {
						w.WriteHeader(503)
						return
					}
				}
				h.ServeHTTP(w, r)
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "service")
			checkFile(t, os.WriteFile(path, []byte(secret), 0600))
			root := t.TempDir()
			checkFile(t, os.Chmod(root, 0700))
			t.Setenv("ACCESS_SECRET_FILE", path)
			t.Setenv("ACCESS_PORT", strings.Split(server.URL, ":")[2])
			t.Setenv("COMPUTE_ROOT", root)
			t.Setenv("COMPUTE_TRUSTED", trusted)
			t.Setenv("COMPUTE_STAGE_RUN_BYTES", fmt.Sprint(tc.run))
			t.Setenv("COMPUTE_STAGE_TOTAL_BYTES", fmt.Sprint(tc.run))
			r, e := compute.Open(ctx)
			checkFile(t, e)
			defer r.Close()
			key, e := r.Run(ctx, ticket, rt.Spec{Image: trusted, Argv: []string{"python3", "-c", "open('/outputs/y','w').write('ok')"}, Output: "y"})
			t.Logf("run=%d file requests=%d created=%t", tc.run, reads.Load(), key != "")
			if tc.name == "exact" {
				checkFile(t, e)
				checkFile(t, r.Local.Cleanup(key))
			} else if key != "" || e == nil || (!large && !errors.Is(e, rt.ErrBudget)) {
				t.Fatal("unexpected launch", e)
			}
			if reads.Load() != tc.reads {
				t.Fatal(reads.Load(), e)
			}
			f.assertDB(t, "SELECT count(*)=1 AND bool_and(closed_at IS NOT NULL) FROM data_access")
			keys, e := r.Local.PreparedKeys()
			checkFile(t, e)
			states, e := r.Local.List(ctx)
			checkFile(t, e)
			// 使用刚好占满实例额度的预留探测退款，元数据场景在首次打开时主动中断。
			probe := rt.Bytes(nil)
			probe.Size = tc.run
			if large {
				// 大清单的单文件上限仍为 800 MB，按原目录结构用多份来源探测。
				probe.Size = 800_000_000
			}
			probe.Open = func(context.Context) (io.ReadCloser, error) { return nil, io.ErrUnexpectedEOF }
			spec := rt.Spec{Image: trusted, Argv: []string{"python3"}, Output: "y", Inputs: map[string]rt.Source{"probe": probe}}
			if large {
				spec.Inputs = map[string]rt.Source{}
				for i := range 7 {
					spec.Inputs[fmt.Sprintf("datasets/%d/probe", i)] = probe
				}
			}
			if _, err := r.Local.Prepare(ctx, spec); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatal("reservation probe", err)
			}
			if len(keys)+len(states) != 0 {
				t.Fatal("residual preparation or container")
			}
		})
	}
}

// TestTicketCount 将选择数与展开份数分别压到边界，所有文件均为零字节。
func TestTicketCount(t *testing.T) {
	f := filesApp(t, nil)
	s := access.Service{Pool: f.db, Files: f.service}
	a := f.upload(t, "")
	d := f.dataset(t, a)
	f.exec(t, `INSERT INTO files(id,owner_id,storage_key,original_name,name,media_type,reserved_bytes,status,size_bytes,sha256)
 SELECT gen_random_uuid(),owner_id,gen_random_uuid(),'x',i::text,media_type,0,status,0,sha256
 FROM files,generate_series(1,2000) i`)
	var ids []string
	checkFile(t, f.db.QueryRow(t.Context(), "SELECT array_agg(id::text ORDER BY name) FROM files").Scan(&ids))
	if len(ids) != 2001 {
		t.Fatal(len(ids))
	}
	f.exec(t, "INSERT INTO dataset_files SELECT $1::text::uuid,id,now() FROM files WHERE name<>'a.dat'", d)
	for _, q := range []access.Selection{{Files: ids}, {Datasets: []string{d}}} {
		if _, err := s.Issue(t.Context(), f.owner, q); err == nil {
			t.Fatal("accepted 2001")
		}
	}
	f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM data_access)")
	f.exec(t, "DELETE FROM dataset_files WHERE file_id=$1::text::uuid", a)
	for _, q := range []access.Selection{{Files: ids[:2000]}, {Datasets: []string{d}}} {
		ticket, err := s.Issue(t.Context(), f.owner, q)
		checkFile(t, err)
		f.assertDB(t, "SELECT count(*)=2000 FROM access_entries WHERE access_id=$1::text::uuid", ticket.ID)
		checkFile(t, s.Revoke(t.Context(), f.owner, ticket.ID))
	}
}
