package compute

import (
	"context"
	"errors"
	"os"
	process "os/exec"
	"testing"
	"time"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
)

func TestExecCrash(t *testing.T) {
	c := config(t)
	if root := os.Getenv("OGMP_EXEC_CHILD"); root != "" {
		c.Root = root
		c.Timeout = 2 * time.Second
		r := open(t, c)
		k, e := r.Create(t.Context(), spec(idle))
		must(t, e)
		must(t, r.Start(t.Context(), k))
		ch := make(chan rt.Chunk)
		go func() {
			if x := <-ch; string(x.Data) == "live\n" {
				os.Exit(0)
			}
		}()
		_, e = r.Exec(t.Context(), k, []string{"python3", "-u", "-c", `import time
f=open('/outputs/y','a')
print('once',file=f,flush=True)
print('live')
time.sleep(3)
print('later',file=f,flush=True)
time.sleep(20)`}, ch)
		t.Fatalf("expected abrupt manager exit, got %v", e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := process.CommandContext(ctx, os.Args[0], "-test.run=^TestExecCrash$")
	cmd.Env = append(os.Environ(), "OGMP_EXEC_CHILD="+c.Root)
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Errorf("%s %v", b, e)
	}
	r := open(t, c)
	list, e := r.List(ctx)
	must(t, e)
	if len(list) != 1 {
		t.Fatal(list)
	}
	s := list[0]
	k := s.Key
	t.Cleanup(func() {
		clean, end := context.WithTimeout(context.Background(), 8*time.Second)
		defer end()
		if err := r.Stop(clean, k); err == nil {
			finish(t, r, k)
		}
	})
	if !s.ExecPending || s.Status != "running" {
		t.Fatal(s)
	}
	if _, e = r.Exec(ctx, k, []string{"true"}, nil); !errors.Is(e, rt.ErrUnknown) {
		t.Fatal(e)
	}
	for range 100 {
		if read(t, r, k) == "once\nlater\n" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	must(t, r.Stop(ctx, k))
	if state(t, r, k).Status != "exited" {
		t.Fatal("still running")
	}
	must(t, r.Remove(ctx, k))
	if got := read(t, r, k); got != "once\nlater\n" {
		t.Fatal(got)
	}
	t.Log("active marker survived, later written once after old timeout", s.ID)
	must(t, r.Cleanup(k))
}

func TestConcurrentTermination(t *testing.T) {
	ctx := t.Context()
	r := open(t, config(t))
	k := start(t, r, idle)
	ectx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan rt.Chunk, 1)
	done := make(chan error, 1)
	go func() {
		res, e := r.Exec(ectx, k, []string{"python3", "-u", "-c", "print('last')"}, ch)
		if e == nil && (!res.Exited || res.ExitCode != 0) {
			e = rt.ErrState
		}
		done <- e
	}()
	select {
	case <-ch:
		cancel()
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
		done <- nil
	case <-time.After(5 * time.Second):
		t.Fatal("no output")
	}
	err := <-done
	if err != nil && (!errors.Is(err, context.Canceled) || errors.Is(err, rt.ErrUnknown) || state(t, r, k).Status != "exited") {
		t.Fatal(err)
	}
}

func TestMutationLocks(t *testing.T) {
	c := config(t)
	f := proxy(t, &c, "")
	r := open(t, c)
	k := start(t, r, idle)
	ctx := t.Context()
	exec(t, r, k, "open('/outputs/y','w').write('proof')", 0)
	for _, step := range []struct{ first, second func() error }{
		{func() error { return r.Stop(ctx, k) }, func() error { return r.Remove(ctx, k) }},
		{func() error { return r.Remove(ctx, k) }, func() error { return r.Cleanup(k) }},
	} {
		f.hold.Store(true)
		done := make(chan error, 1)
		go func() { done <- step.first() }()
		select {
		case resume := <-f.reached:
			err := step.second()
			close(resume)
			must(t, <-done)
			if !errors.Is(err, rt.ErrBusy) || read(t, r, k) != "proof" {
				t.Fatal(err)
			}
		case err := <-done:
			t.Fatal("gate not reached", err)
		case <-time.After(6 * time.Second):
			t.Fatal("gate timeout")
		}
	}
	must(t, r.Cleanup(k))
}
