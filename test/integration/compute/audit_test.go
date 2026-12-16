package compute

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

func engine(t *testing.T) *client.Client {
	t.Helper()
	a, e := client.New(client.WithHost("unix:///var/run/docker.sock"))
	must(t, e)
	t.Cleanup(func() { a.Close() })
	return a
}

func state(t *testing.T, r rt.Runtime, k string) rt.State {
	t.Helper()
	s, e := r.Inspect(t.Context(), k)
	must(t, e)
	return s
}

func finish(t *testing.T, r rt.Runtime, k string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	must(t, r.Remove(ctx, k))
	must(t, r.Cleanup(k))
}

func replacement(t *testing.T, a *client.Client, k string, labels map[string]string) string {
	t.Helper()
	f, e := a.ContainerCreate(t.Context(), client.ContainerCreateOptions{Name: "ogmp-" + k, Config: &container.Config{Image: image, User: "65532", Cmd: []string{"true"}, Labels: labels}})
	must(t, e)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := a.ContainerRemove(ctx, f.ID, client.ContainerRemoveOptions{})
		must(t, err)
	})
	return f.ID
}

func TestAuditRename(t *testing.T) {
	for _, phase := range []string{"running", "exited", "deleted", "conflict"} {
		t.Run(phase, func(t *testing.T) {
			c := config(t)
			ctx := t.Context()
			a := engine(t)
			r := open(t, c)
			k := start(t, r, idle)
			exec(t, r, k, "open('/outputs/y','w').write('proof')", 0)
			id := state(t, r, k).ID
			if phase != "running" {
				must(t, r.Stop(ctx, k))
			}
			_, e := a.ContainerRename(ctx, id, client.ContainerRenameOptions{NewName: "audit-" + k})
			must(t, e)
			if phase == "deleted" || phase == "conflict" {
				_, e = a.ContainerRemove(ctx, id, client.ContainerRemoveOptions{})
				must(t, e)
			}
			must(t, r.Close())
			r = open(t, c)
			var labels map[string]string
			if phase == "conflict" {
				labels = map[string]string{"org.opengmp.runtime.key": k, "org.opengmp.runtime.owner": "foreign"}
			}
			other := replacement(t, a, k, labels)
			if phase == "running" || phase == "exited" {
				list, e := r.List(ctx)
				must(t, e)
				if len(list) != 1 || list[0].ID != id || state(t, r, k).Status != phase {
					t.Fatal(list)
				}
			}
			if phase == "running" {
				must(t, os.WriteFile(filepath.Join(c.Root, k, "removed"), nil, 0600))
				if e = r.Remove(ctx, k); !errors.Is(e, rt.ErrState) {
					t.Fatal(e)
				}
				if e = r.Cleanup(k); e == nil || read(t, r, k) != "proof" {
					t.Fatal("running result lost", e)
				}
				actual, e := a.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
				must(t, e)
				if !actual.Container.State.Running {
					t.Fatal("original stopped")
				}
				t.Log("renamed original running, proof retained", id)
				must(t, r.Stop(ctx, k))
			}
			if phase == "conflict" {
				if e = r.Remove(ctx, k); !errors.Is(e, rt.ErrUnsafe) {
					t.Fatal(e)
				}
				if r.Cleanup(k) == nil || read(t, r, k) != "proof" {
					t.Fatal("conflict lost result")
				}
			} else {
				must(t, r.Remove(ctx, k))
				if read(t, r, k) != "proof" {
					t.Fatal("lost result")
				}
				must(t, r.Cleanup(k))
			}
			actual, e := a.ContainerInspect(ctx, other, client.ContainerInspectOptions{})
			must(t, e)
			if actual.Container.State.Status != "created" {
				t.Fatal("replacement touched")
			}
		})
	}
}

func TestAuditLimits(t *testing.T) {
	c := config(t)
	c.Max = rt.Resources{CPU: 5, MemoryBytes: 9_000_000_000, PIDs: 513}
	c.Default = c.Max
	r := open(t, c)
	ctx := t.Context()
	for _, v := range []rt.Resources{{CPU: 6, MemoryBytes: 9_000_000_000, PIDs: 513}, {CPU: 5, MemoryBytes: 9_000_000_001, PIDs: 513}, {CPU: 5, MemoryBytes: 9_000_000_000, PIDs: 514}} {
		s := spec(idle)
		s.Limits = &v
		if _, e := r.Create(ctx, s); !errors.Is(e, rt.ErrInvalid) {
			t.Fatal(v, e)
		}
	}
	k := start(t, r, idle)
	t.Log(exec(t, r, k, `for f,v in [('cpu.max','500000 100000'),('memory.max','8999997440'),('pids.max','513'),('memory.swap.max','0')]:
 x=open('/sys/fs/cgroup/'+f).read().strip()
 print(f,x)
 assert x==v`, 0))
	unstarted, e := r.Create(ctx, spec(idle))
	must(t, e)
	must(t, r.Close())
	c.Max = rt.Defaults().Max
	c.Default = rt.Defaults().Default
	r = open(t, c)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		must(t, r.Stop(ctx, k))
		finish(t, r, k)
		finish(t, r, unstarted)
	})
	if e = r.Start(ctx, unstarted); !errors.Is(e, rt.ErrUnsafe) {
		t.Fatal(e)
	}
	if _, e = r.Exec(ctx, k, []string{"true"}, nil); !errors.Is(e, rt.ErrUnsafe) {
		t.Fatal(e)
	}
}

func TestFrames(t *testing.T) {
	r := open(t, config(t))
	code := "import os\nfor i in range(400):\n os.write(1,b'out\\n');os.write(2,b'err\\n')"
	k := start(t, r, code+"\nimport time;time.sleep(45)")
	out := exec(t, r, k, code, 0)
	if strings.Count(out, "out\n") != 400 || strings.Count(out, "err\n") != 400 || !strings.Contains(out, "false:out") || !strings.Contains(out, "true:err") {
		t.Fatal("incomplete exec")
	}
	main := logs(t, r, k)
	if strings.Count(main, "out\n") != 400 || strings.Count(main, "err\n") != 400 {
		t.Fatal("incomplete logs")
	}
}

// 旧版缺少引擎绑定。以真实容器和合成的旧版登记文件验证升级边界。
func TestLegacyIdentity(t *testing.T) {
	c := config(t)
	ctx := t.Context()
	r := open(t, c)
	a := engine(t)
	for _, missing := range []bool{false, true} {
		k, e := r.Create(ctx, spec(idle))
		must(t, e)
		id := state(t, r, k).ID
		path := filepath.Join(c.Root, k, "limits")
		original, e := os.ReadFile(path)
		must(t, e)
		var record map[string]json.RawMessage
		must(t, json.Unmarshal(original, &record))
		record["Engine"] = json.RawMessage(`"other-engine"`)
		changed, e := json.Marshal(record)
		must(t, e)
		must(t, os.WriteFile(path, changed, 0600))
		if e = r.Remove(ctx, k); !errors.Is(e, rt.ErrUnsafe) {
			t.Fatal(e)
		}
		for _, field := range []string{"Owner", "Engine", "Key", "StageBytes", "StageFiles"} {
			delete(record, field)
		}
		legacy, e := json.Marshal(record)
		must(t, e)
		must(t, os.WriteFile(path, legacy, 0600))
		if missing {
			_, e = a.ContainerRemove(ctx, id, client.ContainerRemoveOptions{})
			must(t, e)
			if e = r.Remove(ctx, k); !errors.Is(e, rt.ErrUnknown) || r.Cleanup(k) == nil {
				t.Fatal("unbound missing ID", e)
			}
			must(t, os.WriteFile(path, original, 0600))
		}
		finish(t, r, k)
	}
}
