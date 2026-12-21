package compute

import (
	"context"
	"crypto/sha256"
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

func TestStreamTree(t *testing.T) {
	c := config(t)
	c.Stage.TotalFiles = 5
	r := open(t, c)
	s := spec(idle)
	src := rt.Source{Size: 3, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("abc"))), Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("abc")), nil }}
	s.Inputs["src/n/x"] = src
	for _, bad := range []string{"../x", "power/a", "src/n", "/x", "a//b"} {
		s.Inputs[bad] = src
		if _, e := r.Create(t.Context(), s); e == nil {
			t.Fatal("invalid path")
		}
		delete(s.Inputs, bad)
	}
	corrupt := src
	corrupt.Size = 2
	s.Inputs["src/n/x"] = corrupt
	if _, e := r.Create(t.Context(), s); e == nil {
		t.Fatal("overrun")
	}
	s.Inputs["src/n/x"] = src
	k, e := r.Create(t.Context(), s)
	must(t, e)
	must(t, r.Close())
	r = open(t, c)
	rejectBudget(t, r, s)
	dir := filepath.Join(c.Root, k, "inputs/src/n")
	bad := filepath.Join(dir, "unsafe")
	for _, link := range []bool{true, false} {
		if link {
			must(t, os.Symlink("x", bad))
		} else {
			must(t, unix.Mkfifo(bad, 0600))
		}
		if e = r.Start(t.Context(), k); e == nil {
			t.Fatal("unsafe tree")
		}
		must(t, r.Close())
		if other, e := rt.New(t.Context(), c); e == nil {
			other.Close()
			t.Fatal("recount followed unsafe entry")
		}
		must(t, os.Remove(bad))
		r = open(t, c)
	}
	must(t, r.Remove(t.Context(), k))
	rejectBudget(t, r, s)
	must(t, r.Cleanup(k))
	k, e = r.Create(t.Context(), s)
	must(t, e)
	finish(t, r, k)
}

func TestPrepareBoundary(t *testing.T) {
	c := tiny(t)
	r := open(t, c)
	ctx := t.Context()
	p, e := r.Prepare(ctx, spec(idle))
	must(t, e)
	states, e := r.List(ctx)
	must(t, e)
	if len(states) != 0 {
		t.Fatal(states)
	}
	rejectBudget(t, r, spec(idle))
	must(t, r.Cleanup(p.Key()))
	if _, e = p.Create(ctx); e == nil {
		t.Fatal("discarded input accepted")
	}
	p, e = r.Prepare(ctx, spec(idle))
	must(t, e)
	key, e := p.Create(ctx)
	must(t, e)
	if _, e = p.Create(ctx); e == nil || r.Cleanup(key) == nil {
		t.Fatal("duplicate create or early cleanup")
	}
	finish(t, r, key)
}

func TestRejectOldRoot(t *testing.T) {
	for _, kind := range []string{"legacy", "journal", "models"} {
		t.Run(kind, func(t *testing.T) {
			c := config(t)
			r := open(t, c)
			must(t, r.Close())
			dir := filepath.Join(c.Root, strings.Repeat("a", 26))
			must(t, os.MkdirAll(filepath.Join(dir, "outputs"), 0700))
			path := filepath.Join(dir, "outputs", "result")
			must(t, os.WriteFile(path, []byte("keep"), 0600))
			switch kind {
			case "legacy":
				must(t, os.WriteFile(filepath.Join(c.Root, ".runtime-local"), []byte(strings.Repeat("A", 26)), 0600))
			case "journal":
				must(t, os.Mkdir(filepath.Join(c.Root, ".access"), 0700))
			case "models":
				must(t, os.Mkdir(filepath.Join(dir, "models"), 0700))
			}
			if r, e := rt.New(t.Context(), c); e == nil {
				r.Close()
				t.Fatal("old root accepted")
			}
			b, e := os.ReadFile(path)
			if e != nil || string(b) != "keep" {
				t.Fatal("lost legacy output")
			}
		})
	}
}

func TestReconnectedLimit(t *testing.T) {
	c := config(t)
	ctx := t.Context()
	r := open(t, c)
	var keys []string
	for range rt.MaxRunning {
		k, e := r.Create(ctx, spec(idle))
		must(t, e)
		keys = append(keys, k)
		must(t, r.Start(ctx, k))
	}
	must(t, r.Close())
	r = open(t, c)
	defer func() {
		for _, k := range keys {
			must(t, r.Stop(ctx, k))
			finish(t, r, k)
		}
	}()
	k, e := r.Create(ctx, spec(idle))
	must(t, e)
	keys = append(keys, k)
	if e = r.Start(ctx, k); e != rt.ErrBusy {
		t.Fatal(e)
	}
	must(t, r.Stop(ctx, keys[0]))
	must(t, r.Start(ctx, k))
}

func TestStagingCancellation(t *testing.T) {
	c := config(t)
	r := open(t, c)
	s := spec(idle)
	entered := make(chan struct{})
	src := s.Inputs["power"]
	src.Open = func(ctx context.Context) (io.ReadCloser, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s.Inputs["power"] = src
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, e := r.Prepare(ctx, s); done <- e }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked before staging")
	}
	next, stop := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer stop()
	timer := time.AfterFunc(3*time.Second, cancel)
	defer timer.Stop()
	if _, e := r.Prepare(next, spec(idle)); !errors.Is(e, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatal(e)
	}
	cancel()
	if e := <-done; !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
