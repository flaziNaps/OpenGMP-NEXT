package compute

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// 独立客户端只对本测试创建并核验过的完整 ID 设置看门狗。
func watchdog(t *testing.T, r rt.Runtime, k string) {
	t.Helper()
	s, e := r.Inspect(t.Context(), k)
	must(t, e)
	a, e := client.New(client.WithHost("unix:///var/run/docker.sock"))
	must(t, e)
	info, e := a.ContainerInspect(t.Context(), s.ID, client.ContainerInspectOptions{})
	must(t, e)
	h := info.Container.HostConfig
	if h.Privileged || h.AutoRemove || !h.ReadonlyRootfs || h.LogConfig.Type != "local" || h.LogConfig.Config["max-file"] != "2" || h.LogConfig.Config["max-size"] != "65536" {
		t.Fatal("unsafe engine configuration")
	}
	finished := make(chan struct{})
	timer := time.AfterFunc(20*time.Second, func() {
		defer close(finished)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := a.ContainerKill(ctx, s.ID, client.ContainerKillOptions{Signal: "SIGKILL"})
		t.Errorf("watchdog fired %v", err)
	})
	t.Cleanup(func() {
		if !timer.Stop() {
			<-finished
		}
		a.Close()
	})
}

func TestIsolation(t *testing.T) {
	c := config(t)
	r := open(t, c)
	k := start(t, r, idle)
	watchdog(t, r, k)
	t.Log(exec(t, r, k, `import os,ctypes,errno
assert os.getuid()==65532 and not os.path.exists('/var/run/docker.sock')
assert os.listdir('/sys/class/net')==['lo']
for path in ['/inputs/x','/inputs/power','/bad','/outputs/z']:
 try: open(path,'w')
 except OSError: pass
 else: raise AssertionError(path)
for path,expected in [('/dev/shm/a',errno.ENOSPC),('/tmp/x',errno.ENOSPC),('/workspace/x',errno.ENOSPC),('/outputs/y',errno.EFBIG)]:
 try:
  with open(path,'wb',buffering=0) as f:
   for _ in range(96): f.write(bytes(65536))
 except OSError as e:
  print(path,e.errno,os.stat(path).st_size)
  assert e.errno==expected
 else: raise AssertionError(path)
with open('/outputs/y','ab') as f:
 lib=ctypes.CDLL(None,use_errno=True)
 assert lib.fallocate(f.fileno(),1,0,5242880)==-1 and ctypes.get_errno()==1
for line in open('/proc/self/status'):
 if line.startswith(('Uid:','CapEff:','NoNewPrivs:','Seccomp:')):print(line.strip())
for name in ['cpu.max','memory.max','memory.swap.max','pids.max']:print(name,open('/sys/fs/cgroup/'+name).read().strip())`, 0))
}

func TestPressure(t *testing.T) {
	for name, code := range map[string]string{
		"cpu": `import multiprocessing,time
def count():return int(dict(x.split() for x in open('/sys/fs/cgroup/cpu.stat'))['nr_throttled'])
def load():
 end=time.monotonic()+1.5
 while time.monotonic()<end: pass
n=count()
ps=[multiprocessing.Process(target=load) for _ in range(3)]
for p in ps:p.start()
for p in ps:p.join()
print('throttled delta',count()-n)
assert count()>n`,
		"pids": `import subprocess,errno
ps=[]
try:
 for _ in range(35):ps.append(subprocess.Popen(['sleep','3']))
except OSError as e:
 print('children',len(ps),'errno',e.errno)
 assert e.errno==errno.EAGAIN and len(ps)<24
else: raise AssertionError()
finally:
 for p in ps:p.kill();p.wait()`,
		"memory": `x=bytearray(128*1024*1024)`,
		"logs": `print('begin')
for i in range(1024):print('x'*1023)
print('end')`,
	} {
		t.Run(name, func(t *testing.T) {
			r := open(t, config(t))
			// 主进程在看门狗就绪后由受控命令发出放行信号。
			k := start(t, r, "import os,time\nfor _ in range(100):\n if os.path.exists('/tmp/go'):break\n time.sleep(.1)\nelse:exit(120)\n"+code)
			watchdog(t, r, k)
			exec(t, r, k, "open('/tmp/go','w').close()", 0)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			s, e := r.Wait(ctx, k)
			must(t, e)
			out := logs(t, r, k)
			t.Logf("exit=%d oom=%v bytes=%d sample=%.150s", s.ExitCode, s.OOM, len(out), out)
			if name == "memory" {
				if !s.OOM || s.ExitCode != 137 {
					t.Fatal(s)
				}
				return
			}
			if s.ExitCode != 0 {
				t.Fatal(s)
			}
			if name == "logs" && (strings.Contains(out, "begin") || !strings.Contains(out, "end") || len(out) > 150<<10) {
				t.Fatal("rotation")
			}
		})
	}
}

func TestInterrupt(t *testing.T) {
	for _, name := range []string{"timeout", "cancel", "overflow", "slow"} {
		t.Run(name, func(t *testing.T) {
			c := config(t)
			if name == "timeout" {
				c.Timeout = 2 * time.Second
			}
			r := open(t, c)
			k := start(t, r, idle)
			watchdog(t, r, k)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ch := make(chan rt.Chunk)
			done := make(chan error, 1)
			code := "import time;print('live');time.sleep(15)"
			if name == "overflow" {
				code = "print('x'*400000)"
			}
			go func() { _, e := r.Exec(ctx, k, []string{"python3", "-u", "-c", code}, ch); close(ch); done <- e }()
			want := rt.ErrLimit
			switch name {
			case "timeout", "cancel":
				if x := <-ch; string(x.Data) != "live\n" {
					t.Fatal("no live data")
				}
				if err := r.Stop(ctx, k); !errors.Is(err, rt.ErrBusy) {
					t.Fatal(err)
				}
				if err := r.Remove(ctx, k); !errors.Is(err, rt.ErrBusy) {
					t.Fatal(err)
				}
				if err := r.Close(); !errors.Is(err, rt.ErrBusy) {
					t.Fatal(err)
				}
				if name == "cancel" {
					cancel()
					want = context.Canceled
				} else {
					want = context.DeadlineExceeded
				}
			case "overflow":
				for range ch {
				}
			}
			err := <-done
			if !errors.Is(err, want) || errors.Is(err, rt.ErrUnknown) {
				t.Fatal(err)
			}
			s, e := r.Inspect(t.Context(), k)
			must(t, e)
			if s.Status != "exited" || s.ExitCode != 137 {
				t.Fatal(s)
			}
			t.Log(name, s.Status, s.ExitCode)
		})
	}
}

// TestGuardMismatch 在独立测试容器中改变实际 PID 限制，验证主命令和 Exec 均未写入。
func TestGuardMismatch(t *testing.T) {
	for _, phase := range []string{"main", "exec"} {
		t.Run(phase, func(t *testing.T) {
			c := config(t)
			r := open(t, c)
			ctx := t.Context()
			const write = "open('/outputs/y','w').write('ran')"
			code := write
			if phase == "exec" {
				code = idle
			}
			k, e := r.Create(ctx, spec(code))
			must(t, e)
			defer func() { must(t, r.Stop(ctx, k)); finish(t, r, k) }()
			if phase == "exec" {
				must(t, r.Start(ctx, k))
				exec(t, r, k, "pass", 0)
			}
			pids := c.Default.PIDs + 1
			_, e = engine(t).ContainerUpdate(ctx, state(t, r, k).ID, client.ContainerUpdateOptions{Resources: &container.Resources{PidsLimit: &pids}})
			must(t, e)
			var out string
			if phase == "main" {
				must(t, r.Start(ctx, k))
				s, e := r.Wait(ctx, k)
				must(t, e)
				if s.ExitCode != 125 {
					t.Fatal(s)
				}
				out = logs(t, r, k)
			} else {
				out = exec(t, r, k, write, 125)
			}
			if !strings.Contains(out, "guard rejected") || read(t, r, k) != "" {
				t.Fatal(out)
			}
		})
	}
}
