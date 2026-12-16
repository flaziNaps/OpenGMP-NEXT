// Package compute 验证真实 Linux 引擎上的受控计算。
package compute

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"golang.org/x/sys/unix"
)

const image = "docker.io/library/python@sha256:b47659d21a60135f52f162f9a9234784dcef99bdbaf6cd57c8486bfd0eddb29d"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func config(t *testing.T) rt.Config {
	t.Helper()
	if os.Getenv("TEST_COMPUTE") != "1" {
		t.Skip("set TEST_COMPUTE=1")
	}
	c := rt.Defaults()
	c.Root = t.TempDir()
	must(t, os.Chmod(c.Root, 0700))
	c.Trusted = []string{image, "docker.io/library/python@sha256:" + strings.Repeat("0", 64)}
	c.Default = rt.Resources{CPU: 1, MemoryBytes: 96 << 20, PIDs: 24}
	c.WorkBytes = 2 << 20
	c.TempBytes = 2 << 20
	c.OutputBytes = 4 << 20
	c.LogBytes = 64 << 10
	c.StreamBytes = 256 << 10
	c.Timeout = 12 * time.Second
	return c
}

func open(t *testing.T, c rt.Config) rt.Runtime {
	t.Helper()
	r, e := rt.New(t.Context(), c)
	must(t, e)
	t.Cleanup(func() {
		if e := r.Close(); e != nil {
			t.Error(e)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	ok, err := r.Exists(ctx, image)
	must(t, err)
	if !ok {
		must(t, r.Pull(ctx, image))
	}
	return r
}

func spec(code string) rt.Spec {
	return rt.Spec{Image: image, Argv: []string{"python3", "-u", "-c", code}, Inputs: map[string][]byte{"x": []byte("3 4")}, Models: map[string][]byte{"power": []byte("2")}, Output: "y"}
}

const idle = "import time;print('ready');time.sleep(60)"

func start(t *testing.T, r rt.Runtime, code string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	k, e := r.Create(ctx, spec(code))
	if k != "" {
		t.Cleanup(func() {
			ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			if e := r.Stop(ctx, k); e != nil && !errors.Is(e, rt.ErrClosed) && !errors.Is(e, rt.ErrUnsafe) {
				t.Log(e)
			}
			if e := r.Remove(ctx, k); e == nil {
				must(t, r.Cleanup(k))
			} else if !errors.Is(e, rt.ErrClosed) && !errors.Is(e, rt.ErrUnsafe) {
				t.Error(e)
			}
		})
	}
	must(t, e)
	must(t, r.Start(ctx, k))
	t.Log("key", k)
	return k
}

func collect(ch <-chan rt.Chunk, tagged bool) <-chan string {
	done := make(chan string, 1)
	go func() {
		var b strings.Builder
		for x := range ch {
			if tagged {
				fmt.Fprintf(&b, "%t:", x.Stderr)
			}
			b.Write(x.Data)
		}
		done <- b.String()
	}()
	return done
}

func logs(t *testing.T, r rt.Runtime, k string) string {
	t.Helper()
	ch := make(chan rt.Chunk)
	done := collect(ch, false)
	err := r.Logs(t.Context(), k, false, ch)
	close(ch)
	out := <-done
	must(t, err)
	return out
}

func read(t *testing.T, r rt.Runtime, k string) string {
	t.Helper()
	f, e := r.OpenResult(k, "y")
	must(t, e)
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, 100))
	must(t, e)
	return string(b)
}

func exec(t *testing.T, r rt.Runtime, k, code string, want int) string {
	t.Helper()
	ch := make(chan rt.Chunk)
	done := collect(ch, true)
	res, e := r.Exec(t.Context(), k, []string{"python3", "-u", "-c", code}, ch)
	close(ch)
	out := <-done
	if e != nil || !res.Exited || res.ExitCode != want {
		t.Fatalf("exec %+v %v %s logs %s", res, e, out, logs(t, r, k))
	}
	return out
}

func TestCompute(t *testing.T) {
	c := config(t)
	r := open(t, c)
	ctx := t.Context()
	if _, e := rt.New(ctx, c); !errors.Is(e, rt.ErrBusy) {
		t.Fatal(e)
	}
	if err := r.Pull(ctx, "evil.invalid/x:latest"); !errors.Is(err, rt.ErrUnsafe) {
		t.Fatal(err)
	}
	if ok, e := r.Exists(ctx, c.Trusted[1]); e != nil || ok {
		t.Fatal(ok, e)
	}
	must(t, r.Pull(ctx, image))
	ok, e := r.Exists(ctx, image)
	must(t, e)
	if !ok {
		t.Fatal("missing")
	}
	ids, e := r.Images(ctx)
	must(t, e)
	if len(ids) == 0 {
		t.Fatal("empty")
	}
	k := start(t, r, idle)
	must(t, r.Start(ctx, k))
	out := exec(t, r, k, `import sys
x=map(int,open('/inputs/x').read().split())
p=int(open('/models/power').read())
print(sum(i**p for i in x),file=open('/outputs/y','w'))
print('done');print('warning',file=sys.stderr)`, 0)
	if !strings.Contains(out, "false:done") || !strings.Contains(out, "true:warning") {
		t.Fatal(out)
	}
	t.Log(out, read(t, r, k))
	exec(t, r, k, "exit(7)", 7)
	if !strings.Contains(logs(t, r, k), "ready") {
		t.Fatal("missing logs")
	}
	must(t, r.Stop(ctx, k))
	must(t, r.Stop(ctx, k))
	s, e := r.Wait(ctx, k)
	must(t, e)
	t.Log(s)
	must(t, r.Remove(ctx, k))
	must(t, r.Remove(ctx, k))
	if read(t, r, k) != "25\n" {
		t.Fatal("lost output")
	}
	if _, e = r.OpenResult(k, "../limits"); e == nil {
		t.Fatal("traversal")
	}
	must(t, unix.Mkfifo(filepath.Join(c.Root, k, "outputs", "fifo"), 0600))
	if _, e = r.OpenResult(k, "fifo"); !errors.Is(e, rt.ErrUnsafe) {
		t.Fatal(e)
	}
	must(t, os.Symlink("/etc/passwd", filepath.Join(c.Root, k, "outputs", "link")))
	if _, e = r.OpenResult(k, "link"); e == nil {
		t.Fatal("link")
	}
	must(t, r.Cleanup(k))
}
