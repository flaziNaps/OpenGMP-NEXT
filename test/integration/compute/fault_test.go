package compute

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
)

type faults struct {
	hold                               atomic.Bool
	reached                            chan chan struct{}
	offline, loseCreate, denyKill      atomic.Bool
	creates, accepted, rejected, kills atomic.Int32
	collision                          string
}

// 仅代理本测试的私有 Unix Socket。所有未拦截操作都交给真实 Docker。
func proxy(t *testing.T, c *rt.Config, collision string) *faults {
	t.Helper()
	target := c.Socket
	c.Socket = filepath.Join(t.TempDir(), "d.sock")
	listener, e := net.Listen("unix", c.Socket)
	must(t, e)
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", target)
	}}
	p := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: "docker"})
	p.Transport = tr
	f := &faults{collision: collision, reached: make(chan chan struct{}, 1)}
	p.ModifyResponse = func(res *http.Response) error {
		if strings.HasSuffix(res.Request.URL.Path, "/containers/create") {
			if res.StatusCode == 409 {
				f.rejected.Add(1)
			}
			if res.StatusCode == 201 {
				f.accepted.Add(1)
				if f.loseCreate.Load() {
					res.Body.Close()
					panic(http.ErrAbortHandler)
				}
			}
		}
		return nil
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodDelete || strings.HasSuffix(r.URL.Path, "/stop")) && f.hold.Swap(false) {
			resume := make(chan struct{})
			f.reached <- resume
			select {
			case <-resume:
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Second):
				http.Error(w, "test gate expired", 503)
				return
			}
		}
		if f.offline.Load() || f.denyKill.Load() && strings.HasSuffix(r.URL.Path, "/kill") {
			if strings.HasSuffix(r.URL.Path, "/kill") {
				f.kills.Add(1)
			}
			http.Error(w, "injected unavailable", http.StatusServiceUnavailable)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/containers/create") {
			if f.creates.Add(1) == 1 && f.collision != "" {
				q := r.URL.Query()
				q.Set("name", f.collision)
				r.URL.RawQuery = q.Encode()
			}
		}
		p.ServeHTTP(w, r)
	})}
	done := make(chan struct{})
	go func() { defer close(done); server.Serve(listener) }()
	t.Cleanup(func() { server.Close(); <-done; tr.CloseIdleConnections() })
	return f
}

func TestCreateResponse(t *testing.T) {
	for _, mode := range []string{"rejected", "lost"} {
		t.Run(mode, func(t *testing.T) {
			c := tiny(t)
			ctx := t.Context()
			collision := ""
			if mode == "rejected" {

				other := open(t, config(t))
				key, e := other.Create(ctx, spec(idle))
				must(t, e)
				t.Cleanup(func() { finish(t, other, key) })
				collision = "ogmp-" + key

			}
			f := proxy(t, &c, collision)
			f.loseCreate.Store(mode == "lost")
			r := open(t, c)
			k, e := r.Create(ctx, spec(idle))
			if e == nil || f.creates.Load() != 1 {
				t.Fatal(k, e)
			}
			if mode == "rejected" {
				if k != "" || errors.Is(e, rt.ErrUnknown) || f.rejected.Load() != 1 {
					t.Fatal(k, e)
				}
			} else {
				if k == "" || !errors.Is(e, rt.ErrUnknown) || f.accepted.Load() != 1 {
					t.Fatal(k, e)
				}
				rejectBudget(t, r, spec(idle))
				must(t, r.Close())
				r = open(t, c)
				rejectBudget(t, r, spec(idle))
				list, e := r.List(ctx)
				must(t, e)
				if len(list) != 1 || list[0].Key != k || list[0].Status != "created" || f.creates.Load() != 1 {
					t.Fatal(list)
				}
				if r.Start(ctx, k) == nil || r.Cleanup(k) == nil {
					t.Fatal("uncertain create replayed or cleaned")
				}
				t.Log("lost 201, rediscovered", list[0].ID)
				finish(t, r, k)
				f.loseCreate.Store(false)
			}
			k, e = r.Create(ctx, spec(idle))
			must(t, e)
			finish(t, r, k)
		})
	}
}

func TestEngineUnavailable(t *testing.T) {
	c := tiny(t)
	f := proxy(t, &c, "")
	r := open(t, c)
	ctx := t.Context()
	k := start(t, r, idle)
	exec(t, r, k, "open('/outputs/y','w').write('proof')", 0)
	must(t, r.Stop(ctx, k))
	expired, cancel := context.WithCancel(ctx)
	cancel()
	if r.Remove(expired, k) == nil {
		t.Fatal("canceled lookup accepted")
	}
	f.offline.Store(true)
	if r.Remove(ctx, k) == nil || r.Cleanup(k) == nil || read(t, r, k) != "proof" {
		t.Fatal("uncertain deletion")
	}
	f.offline.Store(false)
	must(t, r.Remove(ctx, k))
	f.offline.Store(true)
	if r.Cleanup(k) == nil || read(t, r, k) != "proof" {
		t.Fatal("offline cleanup")
	}
	f.offline.Store(false)
	must(t, r.Cleanup(k))
}

func TestKillFailure(t *testing.T) {
	c := config(t)
	f := proxy(t, &c, "")
	r := open(t, c)
	k := start(t, r, idle)
	watchdog(t, r, k)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ch := make(chan rt.Chunk, 1)
	done := make(chan error, 1)
	go func() {
		_, e := r.Exec(ctx, k, []string{"python3", "-u", "-c", "import time;open('/outputs/y','w').write('proof');print('live');time.sleep(15)"}, ch)
		done <- e
	}()
	select {
	case <-ch:
	case e := <-done:
		t.Fatal(e)
	case <-time.After(5 * time.Second):
		t.Fatal("not started")
	}
	f.denyKill.Store(true)
	cancel()
	e := <-done
	if !errors.Is(e, rt.ErrUnknown) || f.kills.Load() != 1 {
		t.Fatal(e)
	}
	s := state(t, r, k)
	if !s.ExecPending || s.Status != "running" || read(t, r, k) != "proof" {
		t.Fatal(s)
	}
	if _, e = r.Exec(t.Context(), k, []string{"true"}, nil); !errors.Is(e, rt.ErrUnknown) {
		t.Fatal(e)
	}
	f.denyKill.Store(false)
	must(t, r.Stop(t.Context(), k))
	if state(t, r, k).Status != "exited" {
		t.Fatal("still running")
	}
}
