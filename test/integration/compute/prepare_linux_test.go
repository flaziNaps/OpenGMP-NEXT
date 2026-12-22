package compute

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	process "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"golang.org/x/sys/unix"
)

// TestPrepareConcurrent 检查同进程并发恢复不会多退、漏退或影响已有句柄。
func TestPrepareConcurrent(t *testing.T) {
	for _, kind := range []string{"bytes", "entries"} {
		t.Run(kind, func(t *testing.T) {
			c := config(t)
			if kind == "bytes" {
				c.Stage.TotalBytes = 8
			} else {
				c.Stage.TotalFiles = 4
			}
			r := open(t, c)
			s := spec(idle)
			other := cleanupTarget(t, r, "preparing", s)
			failPrepare(t, r, unix.SYS_STATX)
			failPrepare(t, r, unix.SYS_STATX)
			type result struct {
				p *rt.Prepared
				e error
			}
			ch := make(chan result, 6)
			for range cap(ch) {
				go func() { p, e := r.Prepare(t.Context(), s); ch <- result{p, e} }()
			}
			var winners []*rt.Prepared
			for range cap(ch) {
				x := <-ch
				if x.e == nil {
					winners = append(winners, x.p)
				} else if !errors.Is(x.e, rt.ErrBudget) {
					t.Error(x.e)
				}
			}
			if len(winners) != 1 {
				t.Fatal("准入数量异常", len(winners))
			}
			p := winners[0]
			must(t, r.Cleanup(p.Key()))
			must(t, r.Cleanup(p.Key()))
			if _, e := p.Create(t.Context()); e == nil {
				t.Fatal("重放成功")
			}
			next := cleanupTarget(t, r, "preparing", s)
			noRoom(t, r, s)
			must(t, r.Cleanup(other.Key()))
			must(t, r.Cleanup(next.Key()))
		})
	}
}

// TestPrepareACL 验证已有的默认 ACL 在失败、恢复和正常发布后都不被改变。
func TestPrepareACL(t *testing.T) {
	c := tiny(t)
	const name = "system.posix_acl_default"
	// Linux 默认 ACL，仅属主可读写执行。
	acl := []byte{2, 0, 0, 0, 1, 0, 7, 0, 255, 255, 255, 255, 4, 0, 0, 0, 255, 255, 255, 255, 32, 0, 0, 0, 255, 255, 255, 255}
	must(t, unix.Setxattr(c.Root, name, acl, 0))
	check := func() {
		b := make([]byte, 4096)
		n, e := unix.Getxattr(c.Root, name, b)
		must(t, e)
		if !bytes.Equal(b[:n], acl) {
			t.Fatal("默认 ACL 已改变")
		}
	}
	r := open(t, c)
	failPrepare(t, r, unix.SYS_STATX)
	check()
	must(t, r.Close())
	r = open(t, c)
	check()
	p := cleanupTarget(t, r, "preparing", spec(idle))
	check()
	must(t, r.Cleanup(p.Key()))
}

// TestPrepareHandoff 验证成功交接的准备可以重连发现，仅显式放弃才能释放占用。
func TestPrepareHandoff(t *testing.T) {
	c := tiny(t)
	r := open(t, c)
	p := cleanupTarget(t, r, "preparing", spec(idle))
	must(t, r.Close())
	r = open(t, c)
	keys, e := r.PreparedKeys()
	must(t, e)
	if len(keys) != 1 || keys[0] != p.Key() {
		t.Fatal(keys)
	}
	noRoom(t, r, spec(idle))
	assertSettled(t, r, c, keys[0])
	keys, e = r.PreparedKeys()
	must(t, e)
	if len(keys) != 0 {
		t.Fatal(keys)
	}
}

// 按操作和落盘状态设置屏障，避免将别的文件同步误判为根同步。
func interruptPreparation(t *testing.T, r rt.Runtime, c rt.Config, step string, crash bool) error {
	t.Helper()
	var prepared *rt.Prepared
	run := func() error {
		var err error
		prepared, err = r.Prepare(t.Context(), spec(idle))
		return err
	}
	var synced int
	nr := map[string]uint32{
		"record": unix.SYS_LINKAT, "mkdir": unix.SYS_MKDIRAT,
		"open": unix.SYS_OPENAT2, "identity": unix.SYS_STATX,
		"rename": unix.SYS_RENAMEAT2, "unknown": unix.SYS_RENAMEAT2, "conflict": unix.SYS_RENAMEAT2,
		"unlink": unix.SYS_UNLINKAT, "output": unix.SYS_OPENAT, "write": unix.SYS_WRITE,
	}[step]
	if nr == 0 {
		nr = unix.SYS_FSYNC
	}
	err := intercept(t, run, func(call prepareCall) bool {
		switch nr {
		case unix.SYS_FSYNC:
			synced++
			if synced != map[string]int{"file": 1, "root": 2, "limits": 4, "directory": 5, "published": 6, "after": 7}[step] {
				return false
			}
		case unix.SYS_WRITE:
			path, _ := os.Readlink("/proc/self/fd/" + strconv.FormatUint(call.Args[0], 10))
			if !strings.HasPrefix(path, c.Root+"/#") {
				return false
			}
		case unix.SYS_OPENAT:
			if call.Args[2]&unix.O_EXCL == 0 {
				return false
			}
			paths, _ := filepath.Glob(c.Root + "/.prepare-*/inputs/x")
			if len(paths) != 1 {
				return false
			}
		case unix.SYS_RENAMEAT2:
			paths, e := filepath.Glob(c.Root + "/.prepare-*")
			must(t, e)
			if len(paths) != 1 {
				t.Fatal(paths)
			}
			dst := filepath.Join(c.Root, strings.TrimPrefix(filepath.Base(paths[0]), ".prepare-"))
			if step == "unknown" {
				must(t, os.Rename(paths[0], dst))
			}
			if step == "conflict" {
				must(t, os.Mkdir(dst, 0700))
				return false
			}
		}
		if crash {
			os.Exit(76)
		}
		return true
	}, nr)
	if prepared != nil {
		t.Fatal("故障后仍交出句柄", prepared.Key())
	}
	return err
}

func checkPreparation(t *testing.T, r rt.Runtime, c rt.Config, published bool) {
	t.Helper()
	keys, e := r.PreparedKeys()
	must(t, e)
	list, e := r.List(t.Context())
	must(t, e)
	if len(list) != 0 {
		t.Fatal(list)
	}
	if published {
		if len(keys) != 1 {
			t.Fatal(keys)
		}
		noRoom(t, r, spec(idle))
		assertSettled(t, r, c, keys[0])
	} else if len(keys) != 0 {
		t.Fatal(keys)
	}
	p := cleanupTarget(t, r, "preparing", spec(idle))
	noRoom(t, r, spec(idle))
	assertSettled(t, r, c, p.Key())
}

// TestPrepareFault 在真实 ext4 上注入单次 EIO，覆盖返回错误但重命名已生效的情况。
func TestPrepareFault(t *testing.T) {
	for _, step := range []string{"write", "file", "record", "root", "mkdir", "open", "identity", "limits", "output", "directory", "rename", "unknown", "published", "unlink", "after"} {
		t.Run(step, func(t *testing.T) {
			c := tiny(t)
			r := open(t, c)
			if e := interruptPreparation(t, r, c, step, false); !errors.Is(e, unix.EIO) {
				t.Fatal(e)
			}
			checkPreparation(t, r, c, step == "unknown" || step == "published" || step == "unlink" || step == "after")
		})
	}
}

// TestPrepareExit 在指定系统调用前直接退出，父进程不先重试就重连。
func TestPrepareExit(t *testing.T) {
	if step := os.Getenv("OGMP_PREPARE_EXIT"); step != "" {
		var c rt.Config
		must(t, json.NewDecoder(os.Stdin).Decode(&c))
		r, e := rt.New(t.Context(), c)
		must(t, e)
		t.Fatal(interruptPreparation(t, r, c, step, true))
	}
	for _, step := range []string{"write", "record", "mkdir", "open", "limits", "output", "rename", "published", "unlink", "after"} {
		t.Run(step, func(t *testing.T) {
			c := tiny(t)
			must(t, open(t, c).Close())
			data, e := json.Marshal(c)
			must(t, e)
			cmd := process.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPrepareExit$")
			cmd.Env = append(os.Environ(), "OGMP_PREPARE_EXIT="+step)
			cmd.Stdin = bytes.NewReader(data)
			out, e := cmd.CombinedOutput()
			var exit *process.ExitError
			if !errors.As(e, &exit) || exit.ExitCode() != 76 {
				t.Fatal(e, string(out))
			}
			_, e = os.Lstat(filepath.Join(c.Root, ".preparing.json"))
			if os.IsNotExist(e) != (step == "write" || step == "record" || step == "after") {
				t.Fatal(e)
			}
			checkPreparation(t, open(t, c), c, step == "published" || step == "unlink" || step == "after")
		})
	}
}

// TestPrepareEvidence 为记录构造合法校验和，单独验证身份和路径边界。
func TestPrepareEvidence(t *testing.T) {
	for _, step := range []string{"conflict", "bad-key", "owner", "corrupt", "orphan", "link", "nested-link", "foreign", "limits", "preparing", "record-link", "v2"} {
		t.Run(step, func(t *testing.T) {
			c := tiny(t)
			r := open(t, c)
			if err := interruptPreparation(t, r, c, "conflict", false); !errors.Is(err, unix.EEXIST) {
				t.Fatal(err)
			}
			path := filepath.Join(c.Root, ".preparing.json")
			data, e := os.ReadFile(path)
			must(t, e)
			var rec map[string]any
			must(t, json.Unmarshal(data[:len(data)-32], &rec))
			key := rec["Key"].(string)
			tmp := filepath.Join(c.Root, ".prepare-"+key)
			final := filepath.Join(c.Root, key)
			if step != "conflict" {
				must(t, os.Remove(final))
			}
			switch step {
			case "bad-key", "owner":
				if step == "bad-key" {
					rec["Key"] = "../outside"
				} else {
					rec["Owner"] = "foreign"
				}
				body, e := json.Marshal(rec)
				must(t, e)
				sum := sha256.Sum256(body)
				must(t, os.WriteFile(path, append(body, sum[:]...), 0600))
			case "corrupt":
				must(t, os.WriteFile(path, []byte("broken"), 0600))
			case "orphan":
				must(t, os.Remove(path))
			case "link":
				must(t, os.Rename(tmp, final))
				must(t, os.Symlink(final, tmp))
			case "nested-link":
				must(t, os.Symlink("x", tmp+"/inputs/link"))
			case "foreign":
				must(t, os.WriteFile(tmp+"/foreign", []byte("keep"), 0600))
			case "limits":
				b, e := os.ReadFile(tmp + "/limits")
				must(t, e)
				must(t, os.WriteFile(tmp+"/limits", bytes.Replace(b, []byte(key), []byte("other"), 1), 0600))
			case "preparing":
				must(t, os.WriteFile(tmp+"/preparing", []byte("other"), 0600))
			case "record-link":
				must(t, os.Rename(path, path+".copy"))
				must(t, os.Symlink(path+".copy", path))
			case "v2":
				must(t, os.WriteFile(filepath.Join(c.Root, ".runtime-local"), []byte("v2-"+key), 0600))
			}
			before := snap(t, c.Root)
			if step != "v2" {
				if _, e = r.Prepare(t.Context(), spec(idle)); e == nil {
					t.Fatal("异常证据被认领")
				}
			}
			must(t, r.Close())
			if other, e := rt.New(t.Context(), c); e == nil {
				other.Close()
				t.Fatal("异常根被接受")
			}
			if snap(t, c.Root) != before {
				t.Fatal("现场被修改")
			}
		})
	}
}

type failedClose struct{ io.Reader }

func (failedClose) Close() error { return unix.EIO }

// TestPrepareCloseError 验证最后一个来源关闭失败也不能发布。
func TestPrepareCloseError(t *testing.T) {
	c := tiny(t)
	r := open(t, c)
	s := spec(idle)
	src := s.Inputs["x"]
	src.Open = func(context.Context) (io.ReadCloser, error) { return failedClose{strings.NewReader("3 4")}, nil }
	s.Inputs["x"] = src
	if p, e := r.Prepare(t.Context(), s); p != nil || !errors.Is(e, unix.EIO) {
		t.Fatal(p, e)
	}
	checkPreparation(t, r, c, false)
}

// TestPreparePendingPublication 验证上次发布的记录不会阻止其他正式句柄使用或显式放弃。
func TestPreparePendingPublication(t *testing.T) {
	c := config(t)
	c.Stage.TotalBytes = 8
	c.Stage.TotalFiles = 4
	r := open(t, c)
	active := cleanupTarget(t, r, "preparing", spec(idle))
	if e := interruptPreparation(t, r, c, "unlink", false); !errors.Is(e, unix.EIO) {
		t.Fatal(e)
	}
	key, e := active.Create(t.Context())
	must(t, e)
	keys, e := r.PreparedKeys()
	must(t, e)
	if len(keys) != 1 || keys[0] == key {
		t.Fatal(keys)
	}
	must(t, r.Cleanup(keys[0]))
	must(t, r.Cleanup(keys[0]))
	p := cleanupTarget(t, r, "preparing", spec(idle))
	noRoom(t, r, spec(idle))
	must(t, r.Cleanup(p.Key()))
	finish(t, r, key)
}

// TestPrepareMounts 验证创建前拒绝异常的顶层挂载源和额外输出。
func TestPrepareMounts(t *testing.T) {
	for _, name := range []string{"inputs", "outputs", "outputs/y", "outputs/extra"} {
		t.Run(name, func(t *testing.T) {
			c := tiny(t)
			r := open(t, c)
			p := cleanupTarget(t, r, "preparing", spec(idle))
			path := filepath.Join(c.Root, p.Key(), name)
			if name == "outputs/extra" {
				must(t, os.WriteFile(path, nil, 0600))
			} else {
				must(t, os.Rename(path, path+".saved"))
				must(t, os.Symlink(path+".saved", path))
			}
			if _, e := p.Create(t.Context()); !errors.Is(e, rt.ErrUnsafe) {
				t.Fatal(e)
			}
			must(t, os.Remove(path))
			if name != "outputs/extra" {
				must(t, os.Rename(path+".saved", path))
			}
			assertSettled(t, r, c, p.Key())
		})
	}
}

// TestPrepareDirectoryMode 验证继承的默认 ACL 缺少目录执行权限时，空目录也能回滚。
func TestPrepareDirectoryMode(t *testing.T) {
	c := tiny(t)
	r := open(t, c)
	const name = "system.posix_acl_default"
	acl := []byte{2, 0, 0, 0, 1, 0, 6, 0, 255, 255, 255, 255, 4, 0, 0, 0, 255, 255, 255, 255, 32, 0, 0, 0, 255, 255, 255, 255}
	must(t, unix.Setxattr(c.Root, name, acl, 0))
	if p, e := r.Prepare(t.Context(), spec(idle)); p != nil || e == nil {
		t.Fatal(p, e)
	}
	entries, e := os.ReadDir(c.Root)
	must(t, e)
	if len(entries) != 1 || entries[0].Name() != ".runtime-local" {
		t.Fatal(entries)
	}
	must(t, unix.Removexattr(c.Root, name))
	checkPreparation(t, r, c, false)
}
