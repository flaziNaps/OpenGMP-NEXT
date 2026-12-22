package runtime

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
	"github.com/moby/profiles/seccomp"
)

const ownerLabel = "org.opengmp.runtime.owner"
const keyLabel = "org.opengmp.runtime.key"
const user = "65532:65532"

// 仅支持含隔离模式 Python 的可信镜像。主进程和每次 Exec 均先从内核读取限制。
const guard = `
import os,sys,resource,ctypes,errno
def check(v):
 if not v:
  print("runtime guard rejected line",sys._getframe(1).f_lineno,file=sys.stderr)
  raise SystemExit(125)
def read(p): return open(p).read().strip()
def cg(p): return read('/sys/fs/cgroup/'+p)
cpu,mem,pids,work,tmp,out=map(int,sys.argv[1:7])
quota,period=map(int,cg('cpu.max').split())
check(quota==cpu*period and int(cg('memory.max'))==(mem//4096)*4096 and cg('memory.swap.max')=='0' and int(cg('pids.max'))==pids)
status=dict(line.split(':',1) for line in read('/proc/self/status').splitlines() if ':' in line)
check(os.getuid()==65532 and int(status['CapEff'],16)==0 and int(status['CapBnd'],16)==0 and int(status['NoNewPrivs'])==1 and int(status['Seccomp'])==2)
check('docker-default (enforce)' in read('/proc/self/attr/current'))
check(set(os.listdir('/sys/class/net'))=={'lo'})
for path,limit in [('/workspace',work),('/tmp',tmp),('/dev/shm',tmp)]:
 s=os.statvfs(path)
 check(0<s.f_blocks*s.f_frsize<=limit)
for path in ['/','/inputs']: check(os.statvfs(path).f_flag & os.ST_RDONLY)
check(resource.getrlimit(resource.RLIMIT_FSIZE)==(out,out))
lib=ctypes.CDLL(None,use_errno=True)
check(lib.fallocate(-1,0,0,4096)==-1 and ctypes.get_errno()==errno.EPERM)
os.execvp(sys.argv[7],sys.argv[7:])
`

func command(c Config, r Resources, args []string) []string {
	a := []string{"/usr/local/bin/python3", "-I", "-B", "-c", guard}
	for _, v := range []int64{r.CPU, r.MemoryBytes, r.PIDs, c.WorkBytes, c.TempBytes, c.OutputBytes} {
		a = append(a, strconv.FormatInt(v, 10))
	}
	return append(a, args...)
}

func validArgs(args []string) bool {
	if len(args) == 0 || args[0] == "" {
		return false
	}
	for _, s := range args {
		if strings.ContainsRune(s, 0) {
			return false
		}
	}
	return true
}

func host(c Config, r Resources, dir, out string) (*container.HostConfig, error) {
	// KEEP_SIZE 能在文件长度不变时预分配磁盘块，必须同时堵住异步提交路径。
	profile := seccomp.DefaultProfile()
	for _, rule := range profile.Syscalls {
		rule.Names = slices.DeleteFunc(rule.Names, func(n string) bool { return n == "fallocate" || strings.HasPrefix(n, "io_uring_") })
	}
	b, err := json.Marshal(profile)
	if err != nil {
		return nil, err
	}
	tmp := func(size int64) string { return fmt.Sprintf("rw,noexec,nosuid,nodev,size=%d,mode=1777", size) }
	memory := r.MemoryBytes / 4096 * 4096
	h := &container.HostConfig{
		NetworkMode: "none", IpcMode: "private", CgroupnsMode: "private", ReadonlyRootfs: true,
		CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges", "apparmor=docker-default", "seccomp=" + string(b)},
		Resources: container.Resources{NanoCPUs: r.CPU * 1e9, Memory: memory, MemorySwap: memory, PidsLimit: &r.PIDs,
			Ulimits: []*container.Ulimit{{Name: "fsize", Soft: c.OutputBytes, Hard: c.OutputBytes}, {Name: "core", Soft: 0, Hard: 0}}},
		LogConfig: container.LogConfig{Type: "local", Config: map[string]string{"max-size": strconv.FormatInt(c.LogBytes, 10), "max-file": "2", "compress": "false"}},
		Tmpfs:     map[string]string{"/workspace": tmp(c.WorkBytes), "/tmp": tmp(c.TempBytes)}, ShmSize: c.TempBytes,
	}
	for _, name := range []string{"inputs", "outputs/" + out} {
		h.Mounts = append(h.Mounts, mount.Mount{Type: mount.TypeBind, Source: filepath.Join(dir, name), Target: "/" + name, ReadOnly: !strings.HasPrefix(name, "outputs/"), BindOptions: &mount.BindOptions{NonRecursive: true}})
	}
	return h, nil
}

// Prepared 持有已校验的独立副本。只能创建一次，放弃创建时可按 Key 调用 Cleanup。
type Prepared struct {
	d       *docker
	key     string
	options client.ContainerCreateOptions
}

// Key 返回本次暂存的本地句柄。
func (p *Prepared) Key() string { return p.key }

func (d *docker) Create(ctx context.Context, s Spec) (string, error) {
	p, err := d.Prepare(ctx, s)
	if err != nil {
		return "", err
	}
	return p.Create(ctx)
}

func (d *docker) Prepare(ctx context.Context, s Spec) (*Prepared, error) {
	if err := d.enter(); err != nil {
		return nil, err
	}
	defer d.life.RUnlock()
	if !slices.Contains(d.cfg.Trusted, s.Image) {
		return nil, ErrUnsafe
	}
	r := d.cfg.Default
	if s.Limits != nil {
		r = *s.Limits
	}
	if !validArgs(s.Argv) || !filename.MatchString(s.Output) || !r.fits(d.cfg.Max) {
		return nil, ErrInvalid
	}
	u, err := d.cfg.Stage.measure(s)
	if err != nil {
		return nil, err
	}
	if err := d.check(ctx); err != nil {
		return nil, err
	}
	img, err := d.api.ImageInspect(ctx, s.Image)
	if err != nil {
		return nil, err
	}
	if img.Config == nil || len(img.Config.Volumes) > 0 {
		return nil, ErrUnsafe
	}
	// 等待上一批流时仍可取消，避免阻塞授权关闭。
	select {
	case d.staging <- struct{}{}:
		defer func() { <-d.staging }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	key := strings.ToLower(rand.Text())
	// 防止检查或清理与同一份未完成的暂存并发。
	if _, busy := d.locks.LoadOrStore(key, true); busy {
		return nil, ErrBusy
	}
	defer d.locks.Delete(key)
	dir := filepath.Join(d.cfg.Root, key)
	if err = d.prepare(ctx, key, s, r, u); err != nil {
		return nil, err
	}
	identity, err := d.mountIdentity(key)
	if err == nil {
		err = os.WriteFile(d.path(key, "mounts"), identity, 0600)
	}
	if err != nil {
		return nil, errors.Join(ErrUnsafe, err, d.abortPreparation(key))
	}
	h, err := host(d.cfg, r, dir, s.Output)
	if err != nil {
		return nil, errors.Join(err, d.abortPreparation(key))
	}
	cfg := &container.Config{Image: img.ID, User: user, WorkingDir: "/workspace", Entrypoint: []string{""}, Cmd: command(d.cfg, r, s.Argv), NetworkDisabled: true,
		Healthcheck: &container.HealthConfig{Test: []string{"NONE"}}, Labels: map[string]string{ownerLabel: d.owner, keyLabel: key}}
	if err = ctx.Err(); err != nil {
		return nil, errors.Join(err, d.abortPreparation(key))
	}
	if err = d.handoff(key); err != nil {
		return nil, errors.Join(err, d.abortPreparation(key))
	}
	return &Prepared{d, key, client.ContainerCreateOptions{Name: "ogmp-" + key, Config: cfg, HostConfig: h}}, nil
}

// Create 只提交当前准备好的命令。结果不明时保留句柄供重连核对。
func (p *Prepared) Create(ctx context.Context) (string, error) {
	d, key := p.d, p.key
	unlock, err := d.lock(key)
	if err != nil {
		return key, err
	}
	defer unlock()
	dir := filepath.Join(d.cfg.Root, key)
	if err = ctx.Err(); err != nil {
		return key, err
	}
	if err = d.check(ctx); err != nil {
		return key, err
	}
	expected, err := os.ReadFile(d.path(key, "mounts"))
	if err != nil {
		return key, err
	}
	actual, err := d.mountIdentity(key)
	if err != nil || !bytes.Equal(actual, expected) {
		return key, errors.Join(ErrUnsafe, err)
	}
	// 原子交接后即使进程退出，也不能将未确认的创建当成普通暂存失败。
	if err = os.Rename(d.path(key, "preparing"), d.path(key, "creating")); err != nil {
		return key, err
	}
	result, err := d.api.ContainerCreate(ctx, p.options)
	if errdefs.IsInvalidArgument(err) || errdefs.IsNotFound(err) || errdefs.IsConflict(err) {
		// 明确拒绝后恢复未提交标记，清理失败时仍能重试。
		if markErr := os.Rename(d.path(key, "creating"), d.path(key, "preparing")); markErr != nil {
			return key, errors.Join(err, markErr)
		}
		if cleanupErr := d.discard(key); cleanupErr != nil {
			return key, errors.Join(err, cleanupErr)
		}
		return "", err
	}
	if err != nil {
		return key, errors.Join(ErrUnknown, err)
	}
	if !validID.MatchString(result.ID) {
		return key, ErrUnknown
	}
	if len(result.Warnings) > 0 {
		return key, fmt.Errorf("%w: %v", ErrUnsafe, result.Warnings)
	}
	if err = os.WriteFile(filepath.Join(dir, "ready.next"), []byte(result.ID), 0600); err != nil {
		return key, errors.Join(ErrUnknown, err)
	}
	if err = os.Rename(d.path(key, "ready.next"), d.path(key, "ready")); err != nil {
		return key, errors.Join(ErrUnknown, err)
	}
	return key, nil
}
