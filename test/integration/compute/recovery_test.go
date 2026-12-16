package compute

import (
	"context"
	"errors"
	"os"
	process "os/exec"
	"path/filepath"
	"testing"
	"time"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// 子进程直接退出，未调用 Close 或停止容器。父进程通过同一私有目录重新发现容器。
func TestRecovery(t *testing.T) {
	c := config(t)
	if dir := os.Getenv("OGMP_RECOVERY_CHILD"); dir != "" {
		c.Root = dir
		r := open(t, c)
		k, e := r.Create(t.Context(), spec("import time;f=open('/outputs/y','a');print('once',file=f,flush=True);time.sleep(2);print('later',file=f,flush=True);time.sleep(45)"))
		must(t, e)
		must(t, r.Start(t.Context(), k))
		for i := 0; i < 50; i++ {
			if read(t, r, k) == "once\n" {
				os.Exit(0)
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("no computation")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	cmd := process.CommandContext(ctx, os.Args[0], "-test.run=^TestRecovery$")
	cmd.Env = append(os.Environ(), "OGMP_RECOVERY_CHILD="+c.Root)
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("%s %v", b, err)
	}
	r := open(t, c)
	states, e := r.List(ctx)
	must(t, e)
	if len(states) != 1 {
		t.Fatal(states)
	}
	k := states[0].Key
	t.Cleanup(func() {
		ctx, end := context.WithTimeout(context.Background(), 8*time.Second)
		defer end()
		must(t, r.Stop(ctx, k))
		must(t, r.Remove(ctx, k))
		must(t, r.Cleanup(k))
	})
	other := open(t, config(t))
	if err = other.Remove(ctx, k); !errors.Is(err, rt.ErrUnsafe) {
		t.Fatal(err)
	}
	if err = other.Stop(ctx, k); !errors.Is(err, rt.ErrUnsafe) {
		t.Fatal(err)
	}
	if a, e := other.List(ctx); e != nil || len(a) != 0 {
		t.Fatal(a, e)
	}
	for i := 0; i < 60 && read(t, r, k) != "once\nlater\n"; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	s, e := r.Inspect(ctx, k)
	must(t, e)
	t.Log(s, read(t, r, k))
	if s.ID != states[0].ID || s.Status != "running" || read(t, r, k) != "once\nlater\n" {
		t.Fatal("lost or replayed")
	}
	exec(t, r, k, "print('recovered')", 0)
}

func TestAdmission(t *testing.T) {
	c := config(t)
	r := open(t, c)
	ctx := t.Context()
	for _, name := range []string{"/var/run/docker.sock", "../x", "a/b", ".", "..", ""} {
		s := spec(idle)
		s.Models = map[string][]byte{name: nil}
		if _, e := r.Create(ctx, s); !errors.Is(e, rt.ErrInvalid) {
			t.Fatal(e)
		}
	}
	for _, limit := range []rt.Resources{{}, {CPU: -1, MemoryBytes: 1 << 28, PIDs: 20}, {CPU: 5, MemoryBytes: 1 << 28, PIDs: 20}, {CPU: 1, MemoryBytes: 9_000_000_000, PIDs: 20}, {CPU: 1, MemoryBytes: 1 << 28, PIDs: 513}} {
		s := spec(idle)
		s.Limits = &limit
		if _, e := r.Create(ctx, s); !errors.Is(e, rt.ErrInvalid) {
			t.Fatal(e)
		}
	}
	k, e := r.Create(ctx, spec(idle))
	must(t, e)
	path := filepath.Join(c.Root, k, "inputs", "x")
	must(t, os.Rename(path, path+".old"))
	must(t, os.Symlink("/etc/hosts", path))
	if err := r.Start(ctx, k); !errors.Is(err, rt.ErrUnsafe) {
		t.Errorf("replaced source: %v", err)
		r.Stop(ctx, k)
	}
	must(t, r.Remove(ctx, k))
	must(t, r.Cleanup(k))
	must(t, r.Close())
	must(t, r.Close())
	if _, e = r.Images(ctx); !errors.Is(e, rt.ErrClosed) {
		t.Fatal(e)
	}
}

func TestDefault(t *testing.T) {
	c := config(t)
	c.Default = rt.Defaults().Default
	r := open(t, c)
	k := start(t, r, "print(open('/sys/fs/cgroup/memory.max').read())")
	s, e := r.Wait(t.Context(), k)
	must(t, e)
	t.Log(logs(t, r, k))
	if s.ExitCode != 0 {
		t.Fatal(s)
	}
}

func TestLogFollow(t *testing.T) {
	c := config(t)
	r := open(t, c)
	k := start(t, r, idle)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ch := make(chan rt.Chunk, 2)
	done := make(chan error, 1)
	go func() { done <- r.Logs(ctx, k, true, ch) }()
	select {
	case b := <-ch:
		if string(b.Data) != "ready\n" {
			t.Fatal(string(b.Data))
		}
	case err := <-done:
		t.Fatal("early EOF", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("follow hung")
	}
	s, e := r.Inspect(t.Context(), k)
	must(t, e)
	if s.Status != "running" {
		t.Fatal(s)
	}
}

func TestForeign(t *testing.T) {
	c := config(t)
	r := open(t, c)
	api, err := client.New(client.WithHost("unix://" + c.Socket))
	must(t, err)
	defer api.Close()
	ctx := t.Context()
	// 仅创建未启动的负对照，不接触宿主已有容器。
	f, err := api.ContainerCreate(ctx, client.ContainerCreateOptions{Config: &container.Config{Image: image, User: "65532", Cmd: []string{"true"}}})
	must(t, err)
	defer func() {
		clean, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, e := api.ContainerRemove(clean, f.ID, client.ContainerRemoveOptions{})
		must(t, e)
	}()
	if e := r.Remove(ctx, f.ID); !errors.Is(e, rt.ErrUnsafe) {
		t.Fatal(e)
	}
	if e := r.Stop(ctx, f.ID); !errors.Is(e, rt.ErrUnsafe) {
		t.Fatal(e)
	}
	inspect, e := api.ContainerInspect(ctx, f.ID, client.ContainerInspectOptions{})
	must(t, e)
	if inspect.Container.State.Status != "created" {
		t.Fatal("foreign state changed")
	}
}
