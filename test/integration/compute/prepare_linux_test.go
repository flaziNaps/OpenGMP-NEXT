package compute

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	process "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"golang.org/x/sys/unix"
)

// 只限制当前线程。退出时销毁线程，恢复操作不会继承故障。
func failPrepare(t *testing.T, r rt.Runtime, syscalls ...uint32) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		filter := []unix.SockFilter{{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS}}
		action := uint32(unix.SECCOMP_RET_ERRNO | uint32(unix.EIO))
		if os.Getenv("OGMP_PREPARE_EXIT") != "" {
			action = unix.SECCOMP_RET_KILL_PROCESS
		}
		for _, nr := range syscalls {
			// 仅拦截凭据的独占创建，允许子进程加载动态库和读取运行时配置。
			if nr == unix.SYS_OPENAT {
				filter = append(filter,
					unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: nr, Jf: 3},
					unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 16 + 2*8},
					unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, K: unix.O_EXCL, Jf: 1},
					unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: action},
					unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS})
				continue
			}
			filter = append(filter,
				unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: nr, Jf: 1},
				unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: action})
		}
		filter = append(filter, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW})
		prog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			done <- err
			return
		}
		if err := unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&prog)), 0, 0); err != nil {
			done <- err
			return
		}
		p, err := r.Prepare(t.Context(), spec(idle))
		if p != nil {
			err = errors.New("失败仍返回 Prepared")
		}
		done <- err
	}()
	if e := <-done; !errors.Is(e, unix.EIO) {
		t.Fatalf("未命中故障：%v", e)
	}
}

// TestPrepareIdentity 验证失败后不需要从磁盘找回 key 即可继续运行。
func TestPrepareIdentity(t *testing.T) {
	for _, mode := range []string{"same", "reopen"} {
		t.Run(mode, func(t *testing.T) {
			c := tiny(t)
			f := proxy(t, &c, "")
			r := open(t, c)
			failPrepare(t, r, unix.SYS_STATX)
			slot, slotErr := os.ReadDir(filepath.Join(c.Root, ".prepare"))
			if f.creates.Load() != 0 {
				t.Fatal("意外创建容器")
			}
			if mode == "reopen" {
				must(t, r.Close())
				r = open(t, c)
			}
			for range 2 {
				p := cleanupTarget(t, r, "preparing", spec(idle))
				noRoom(t, r, spec(idle))
				must(t, r.Cleanup(p.Key()))
				must(t, r.Cleanup(p.Key()))
				must(t, r.Close())
				r = open(t, c)
			}
			must(t, slotErr)
			if len(slot) != 0 {
				t.Fatal(slot)
			}
			entries, e := os.ReadDir(c.Root)
			must(t, e)
			if len(entries) != 1 {
				t.Fatal(entries)
			}
		})
	}
}

// TestPrepareExit 在 mkdir 后、首次身份读取前和发布前终止实际子进程。
func TestPrepareExit(t *testing.T) {
	if point := os.Getenv("OGMP_PREPARE_EXIT"); point != "" {
		var c rt.Config
		must(t, json.NewDecoder(os.Stdin).Decode(&c))
		r, e := rt.New(t.Context(), c)
		must(t, e)
		must(t, unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{}))
		nr := uint32(unix.SYS_STATX)
		if point == "credential" {
			nr = unix.SYS_FCHMOD
		}
		if point == "publish" {
			nr = unix.SYS_RENAMEAT2
		}
		if point == "restore" {
			nr = unix.SYS_FREMOVEXATTR
		}
		failPrepare(t, r, nr)
		t.Fatal("未终止")
	}
	for _, point := range []string{"restore", "identity", "credential", "publish"} {
		t.Run(point, func(t *testing.T) {
			c := tiny(t)
			r := open(t, c)
			must(t, r.Close())
			b, e := json.Marshal(c)
			must(t, e)
			cmd := process.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPrepareExit$")
			cmd.Env = append(os.Environ(), "OGMP_PREPARE_EXIT="+point)
			cmd.Stdin = strings.NewReader(string(b))
			out, e := cmd.CombinedOutput()
			var exit *process.ExitError
			if !errors.As(e, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != unix.SIGSYS {
				t.Fatalf("%v %s", e, out)
			}
			entries, e := os.ReadDir(filepath.Join(c.Root, ".prepare"))
			must(t, e)
			if point == "publish" {
				if len(entries) != 2 || entries[0].Name() != "limits" || entries[1].Name() != "preparing" {
					t.Fatal(entries)
				}
			} else if len(entries) != 0 {
				t.Fatal(entries)
			}
			r = open(t, c)
			p := cleanupTarget(t, r, "preparing", spec(idle))
			noRoom(t, r, spec(idle))
			must(t, r.Cleanup(p.Key()))
		})
	}
}

// TestPrepareRollback 在回滚也失败时，必须先结算旧预留，再允许新的准入。
func TestPrepareRollback(t *testing.T) {
	for _, tc := range []struct {
		name  string
		calls []uint32
	}{
		{"intent", []uint32{unix.SYS_FSETXATTR}},
		{"sync", []uint32{unix.SYS_FSYNC}},
		{"credential", []uint32{unix.SYS_OPENAT, unix.SYS_UNLINKAT}},
		{"restore", []uint32{unix.SYS_FREMOVEXATTR}},
		{"publish", []uint32{unix.SYS_RENAMEAT2, unix.SYS_UNLINKAT}},
	} {
		for _, mode := range []string{"same", "reopen"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				c := tiny(t)
				r := open(t, c)
				failPrepare(t, r, tc.calls...)
				if tc.name == "credential" {
					slot := filepath.Join(c.Root, ".prepare")
					entries, e := os.ReadDir(slot)
					must(t, e)
					if len(entries) != 0 {
						t.Fatal(entries)
					}
					_, e = unix.Getxattr(slot, "user.opengmp.prepare", nil)
					must(t, e)
				}
				if tc.name == "publish" {
					entries, e := os.ReadDir(filepath.Join(c.Root, ".prepare"))
					must(t, e)
					if len(entries) != 2 {
						t.Fatal(entries)
					}
				}
				if mode == "reopen" {
					must(t, r.Close())
					r = open(t, c)
				} else {
					failPrepare(t, r, tc.calls...)
				}
				p := cleanupTarget(t, r, "preparing", spec(idle))
				noRoom(t, r, spec(idle))
				must(t, r.Cleanup(p.Key()))
				must(t, r.Close())
				r = open(t, c)
				p = cleanupTarget(t, r, "preparing", spec(idle))
				must(t, r.Cleanup(p.Key()))
			})
		}
	}
}

// TestPrepareOwnership 检查槽位冲突、归属损坏或替换时原件不会被清理。
func TestPrepareOwnership(t *testing.T) {
	for _, mode := range []string{"conflict", "replace", "link", "corrupt", "foreign", "unbound"} {
		t.Run(mode, func(t *testing.T) {
			c := tiny(t)
			r := open(t, c)
			slot := filepath.Join(c.Root, ".prepare")
			other := t.TempDir()
			if mode == "conflict" {
				must(t, os.Mkdir(slot, 0700))
			} else {
				if mode == "unbound" {
					failPrepare(t, r, unix.SYS_STATX)
				} else {
					failPrepare(t, r, unix.SYS_RENAMEAT2, unix.SYS_UNLINKAT)
				}
				switch mode {
				case "replace", "link", "unbound":
					must(t, os.Rename(slot, filepath.Join(other, "original")))
					if mode == "link" {
						must(t, os.Symlink(other, slot))
					} else {
						must(t, os.Mkdir(slot, 0700))
					}
				case "corrupt":
					must(t, unix.Setxattr(slot, "user.opengmp.prepare", []byte("broken"), 0))
				case "foreign":
					must(t, r.Close())
					c = tiny(t)
					r = open(t, c)
					dst := filepath.Join(c.Root, ".prepare")
					must(t, os.Rename(slot, dst))
					slot = dst
				}
			}
			path := filepath.Join(slot, "preparing")
			if mode == "link" {
				path = filepath.Join(other, "preparing")
			}
			must(t, os.WriteFile(path, []byte("keep"), 0600))
			if _, e := r.Prepare(t.Context(), spec(idle)); e == nil {
				t.Fatal("接管冲突槽位")
			}
			must(t, r.Close())
			if x, e := rt.New(t.Context(), c); e == nil {
				x.Close()
				t.Fatal("重连接管冲突槽位")
			}
			b, e := os.ReadFile(path)
			must(t, e)
			if string(b) != "keep" {
				t.Fatal("原件被修改")
			}
		})
	}
}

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

// 复现旧版在写入根记录和默认 ACL 后、执行 mkdir 前退出的现场。
type legacyPreparation struct {
	Owner, Engine, Key string
	Bytes, Files       int64
	Target             struct {
		Inode uint64
		Born  unix.StatxTimestamp
	}
}

func (p legacyPreparation) birthACL() []byte {
	sum := sha256.Sum256([]byte(p.Owner + "\x00" + p.Engine + "\x00" + p.Key))
	// Linux POSIX ACL xattr v2，头和各项均为小端。
	b := binary.LittleEndian.AppendUint32(nil, 2)
	entry := func(tag, perm uint16, id uint32) {
		b = binary.LittleEndian.AppendUint16(b, tag)
		b = binary.LittleEndian.AppendUint16(b, perm)
		b = binary.LittleEndian.AppendUint32(b, id)
	}
	const undefined = ^uint32(0)
	entry(1, 7, undefined)
	for i := range uint32(5) {
		entry(2, 0, (i+1)<<28|binary.LittleEndian.Uint32(sum[4*i:])>>4)
	}
	entry(4, 0, undefined)
	entry(16, 0, undefined)
	entry(32, 0, undefined)
	return b
}

func storePreparation(t *testing.T, path string, p legacyPreparation) {
	t.Helper()
	data, e := json.Marshal(p)
	must(t, e)
	sum := sha256.Sum256(data)
	must(t, unix.Setxattr(path, "user.opengmp.prepare", append(data, sum[:]...), 0))
}

// TestPrepareLegacy 检查自然继承旧 ACL 的外部目录，以及两份摘要有效但额度冲突的记录。
func TestPrepareLegacy(t *testing.T) {
	for _, mode := range []uint32{0700, 01700} {
		for _, conflict := range []bool{false, true} {
			t.Run(fmt.Sprintf("%o/conflict=%t", mode, conflict), func(t *testing.T) {
				c := tiny(t)
				r := open(t, c)
				current := cleanupTarget(t, r, "preparing", spec(idle))
				var p legacyPreparation
				data, e := os.ReadFile(filepath.Join(c.Root, current.Key(), "limits"))
				must(t, e)
				must(t, json.Unmarshal(data, &p))
				must(t, r.Cleanup(current.Key()))
				must(t, r.Close())
				p.Bytes, p.Files = 4, 2
				storePreparation(t, c.Root, p)
				must(t, unix.Setxattr(c.Root, "system.posix_acl_default", p.birthACL(), 0))
				slot := filepath.Join(c.Root, ".prepare")
				must(t, unix.Mkdir(slot, mode))
				var before, after unix.Statx_t
				stat := func(st *unix.Statx_t) {
					must(t, unix.Statx(unix.AT_FDCWD, slot, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BASIC_STATS|unix.STATX_BTIME, st))
				}
				stat(&before)
				if conflict {
					p.Target.Inode, p.Target.Born = before.Ino, before.Btime
					p.Bytes = 77
					storePreparation(t, slot, p)
				}
				if x, e := rt.New(t.Context(), c); e == nil {
					x.Close()
					t.Error("错误接管旧现场")
				}
				stat(&after)
				if before.Ino != after.Ino || before.Btime != after.Btime || before.Mode != after.Mode {
					t.Fatal("原目录变化")
				}
			})
		}
	}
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
