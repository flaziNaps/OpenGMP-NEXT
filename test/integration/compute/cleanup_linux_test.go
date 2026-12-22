package compute

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	process "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"golang.org/x/sys/unix"
)

// 将删除限制留在专用线程上，退出时由 Go 销毁线程。句柄内允许删除，根下只禁止指定类型。
func restrictCleanup(t *testing.T, root, key string, right uint64, run func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		if err := restrictRemoval(filepath.Join(root, key), right); err != nil {
			done <- err
			return
		}
		done <- run()
	}()
	if err := <-done; !errors.Is(err, unix.EACCES) {
		t.Fatalf("未命中删除故障：%v", err)
	}
}

func restrictRemoval(path string, right uint64) error {
	attr := unix.LandlockRulesetAttr{Handled_access_fs: right}
	fd, _, e := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), 8, 0)
	if e != 0 {
		return e
	}
	defer unix.Close(int(fd))
	dir, err := unix.Open(path, unix.O_PATH|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	rule := unix.LandlockPathBeneathAttr{Allowed_access: right, Parent_fd: int32(dir)}
	_, _, e = unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, fd, unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0)
	if e != 0 {
		return e
	}
	if err = unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	_, _, e = unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0)
	if e != 0 {
		return e
	}
	return nil
}

func cleanupTarget(t *testing.T, r rt.Runtime, phase string, s rt.Spec) *rt.Prepared {
	t.Helper()
	p, e := r.Prepare(t.Context(), s)
	must(t, e)
	if phase == "removed" {
		k, e := p.Create(t.Context())
		must(t, e)
		must(t, r.Remove(t.Context(), k))
	}
	return p
}

func assertSettled(t *testing.T, r rt.Runtime, c rt.Config, key string) {
	t.Helper()
	must(t, r.Cleanup(key))
	must(t, r.Cleanup(key))
	dirs, e := os.ReadDir(c.Root)
	must(t, e)
	if len(dirs) != 1 || dirs[0].Name() != ".runtime-"+c.Instance {
		t.Fatal("残留", dirs)
	}
	p, e := r.Prepare(t.Context(), spec(idle))
	must(t, e)
	must(t, r.Cleanup(p.Key()))
}

// TestCleanupFinalRemoval 验证内容已清空但最后一级目录未删除时的重试与计量。
func TestCleanupFinalRemoval(t *testing.T) {
	for _, phase := range []string{"preparing", "removed"} {
		for _, mode := range []string{"same", "reopen"} {
			t.Run(phase+"/"+mode, func(t *testing.T) {
				c := tiny(t)
				r := open(t, c)
				p := cleanupTarget(t, r, phase, spec(idle))
				k := p.Key()
				restrictCleanup(t, c.Root, k, unix.LANDLOCK_ACCESS_FS_REMOVE_DIR, func() error { return r.Cleanup(k) })
				entries, e := os.ReadDir(filepath.Join(c.Root, k))
				must(t, e)
				if len(entries) != 0 {
					t.Fatal("未到末级删除", entries)
				}
				noRoom(t, r, spec(idle))
				if mode == "reopen" {
					must(t, r.Close())
					r = open(t, c)
					noRoom(t, r, spec(idle))
				}
				assertSettled(t, r, c, k)
				must(t, r.Close())
				assertSettled(t, open(t, c), c, k)
			})
		}
	}
}

func noRoom(t *testing.T, r rt.Runtime, s rt.Spec) {
	t.Helper()
	if p, e := r.Prepare(t.Context(), s); p != nil || !errors.Is(e, rt.ErrBudget) {
		t.Fatalf("预算提前释放：%v", e)
	}
}

func cleanupPath(c rt.Config, key string) string { return filepath.Join(c.Root, ".cleanup-"+key) }

// TestCleanupProcessExit 在三个故障点直接退出专用子进程，不调用 Close。
func TestCleanupProcessExit(t *testing.T) {
	if mode := os.Getenv("OGMP_CLEANUP_WINDOW"); mode != "" {
		var c rt.Config
		must(t, json.NewDecoder(os.Stdin).Decode(&c))
		r, e := rt.New(t.Context(), c)
		must(t, e)
		k := os.Getenv("OGMP_CLEANUP_KEY")
		switch mode {
		case "publish":
			must(t, os.Chmod(c.Root, 0500))
			if e = r.Cleanup(k); !errors.Is(e, unix.EACCES) {
				t.Fatal(e)
			}
		case "directory", "record":
			right := uint64(unix.LANDLOCK_ACCESS_FS_REMOVE_DIR)
			if mode == "record" {
				right = unix.LANDLOCK_ACCESS_FS_REMOVE_FILE
			}
			restrictCleanup(t, c.Root, k, right, func() error { return r.Cleanup(k) })
		}
		noRoom(t, r, spec(idle))
		os.Exit(0)
	}
	for _, phase := range []string{"preparing", "removed"} {
		for _, mode := range []string{"publish", "directory", "record"} {
			t.Run(phase+"/"+mode, func(t *testing.T) {
				c := tiny(t)
				r := open(t, c)
				k := cleanupTarget(t, r, phase, spec(idle)).Key()
				must(t, r.Close())
				cfg, e := json.Marshal(c)
				must(t, e)
				cmd := process.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCleanupProcessExit$")
				cmd.Env = append(os.Environ(), "OGMP_CLEANUP_WINDOW="+mode, "OGMP_CLEANUP_KEY="+k)
				cmd.Stdin = strings.NewReader(string(cfg))
				out, e := cmd.CombinedOutput()
				must(t, os.Chmod(c.Root, 0700))
				if e != nil {
					t.Fatalf("%v %s", e, out)
				}
				entries, dirErr := os.ReadDir(filepath.Join(c.Root, k))
				_, recordErr := os.Lstat(cleanupPath(c, k))
				switch mode {
				case "publish":
					if !os.IsNotExist(recordErr) {
						t.Fatal("凭据意外发布")
					}
					for _, name := range []string{phase, "limits", "inputs/x", "outputs/y"} {
						_, e := os.Stat(filepath.Join(c.Root, k, name))
						must(t, e)
					}
				case "directory":
					must(t, recordErr)
					must(t, dirErr)
					if len(entries) != 0 {
						t.Fatal(entries)
					}
				case "record":
					must(t, recordErr)
					if !os.IsNotExist(dirErr) {
						t.Fatal("未到记录收尾阶段", dirErr)
					}
				}
				r = open(t, c)
				if list, e := r.List(t.Context()); e != nil || len(list) != 0 {
					t.Fatal(list, e)
				}
				noRoom(t, r, spec(idle))
				assertSettled(t, r, c, k)
			})
		}
	}
}

// TestCleanupAccounting 单独收紧一项预算，用无关句柄检测重复退款。
func TestCleanupAccounting(t *testing.T) {
	for _, limit := range []string{"bytes", "entries"} {
		t.Run(limit, func(t *testing.T) {
			c := config(t)
			batch := spec(idle)
			batch.Inputs = map[string]rt.Source{"dir/empty": rt.Bytes(nil), "dir/x": rt.Bytes([]byte("a"))}
			small := spec(idle)
			small.Inputs = map[string]rt.Source{"x": rt.Bytes([]byte("b"))}
			if limit == "bytes" {
				c.Stage.TotalBytes = 4099
			} else {
				c.Stage.TotalFiles = 5
			}
			r := open(t, c)
			other := cleanupTarget(t, r, "preparing", small)
			p := cleanupTarget(t, r, "preparing", batch)
			k := p.Key()
			restrictCleanup(t, c.Root, k, unix.LANDLOCK_ACCESS_FS_REMOVE_DIR, func() error { return r.Cleanup(k) })
			must(t, r.Close())
			reduced := c
			if limit == "bytes" {
				reduced.Stage.TotalBytes = 1
			} else {
				reduced.Stage.TotalFiles = 1
			}
			r = open(t, reduced)
			noRoom(t, r, small)
			must(t, r.Close())
			r = open(t, c)
			exact := cleanupTarget(t, r, "preparing", small)
			noRoom(t, r, small)
			start := make(chan struct{})
			done := make(chan error, 12)
			for range cap(done) {
				go func() { <-start; done <- r.Cleanup(k) }()
			}
			close(start)
			successes := 0
			for range cap(done) {
				if e := <-done; e == nil {
					successes++
				} else if !errors.Is(e, rt.ErrBusy) {
					t.Fatal(e)
				}
			}
			if successes == 0 {
				t.Fatal("并发重试未完成")
			}
			must(t, r.Cleanup(k))
			again := cleanupTarget(t, r, "preparing", batch)
			noRoom(t, r, small)
			must(t, r.Cleanup(other.Key()))
			probe := cleanupTarget(t, r, "preparing", small)
			for _, p := range []*rt.Prepared{probe, exact, again} {
				must(t, r.Cleanup(p.Key()))
			}
		})
	}
}

// TestCleanupAdmission 验证凭据发布失败不破坏原结果，同一 Prepared 不能重放。
func TestCleanupAdmission(t *testing.T) {
	for _, phase := range []string{"preparing", "removed"} {
		t.Run(phase, func(t *testing.T) {
			c := tiny(t)
			f := proxy(t, &c, "")
			r := open(t, c)
			ctx := t.Context()
			p, e := r.Prepare(ctx, spec("open('/outputs/y','w').write('proof')"))
			must(t, e)
			k := p.Key()
			if phase == "removed" {
				_, e = p.Create(ctx)
				must(t, e)
				must(t, r.Start(ctx, k))
				_, e = r.Wait(ctx, k)
				must(t, e)
				must(t, r.Remove(ctx, k))
				if read(t, r, k) != "proof" {
					t.Fatal("结果丢失")
				}
			}
			must(t, os.Chmod(c.Root, 0500))
			e = r.Cleanup(k)
			must(t, os.Chmod(c.Root, 0700))
			if !errors.Is(e, unix.EACCES) {
				t.Fatal(e)
			}
			if _, e = p.Create(ctx); e == nil {
				t.Fatal("清理后创建")
			}
			noRoom(t, r, spec(idle))
			if phase == "removed" && read(t, r, k) != "proof" {
				t.Fatal("结果丢失")
			}
			restrictCleanup(t, c.Root, k, unix.LANDLOCK_ACCESS_FS_REMOVE_DIR, func() error { return r.Cleanup(k) })
			if phase == "removed" {
				f.offline.Store(true)
				if r.Cleanup(k) == nil {
					t.Fatal("离线退款")
				}
				f.offline.Store(false)
				noRoom(t, r, spec(idle))
			}
			assertSettled(t, r, c, k)
		})
	}
}

// TestDiscardRollback 将部分传输失败与根不可写叠加，重连仍须保留整批预留。
func TestDiscardRollback(t *testing.T) {
	for _, mode := range []string{"same", "reopen", "known"} {
		t.Run(mode, func(t *testing.T) {
			c := tiny(t)
			r := open(t, c)
			s := spec(idle)
			src := s.Inputs["power"]
			src.Open = func(context.Context) (io.ReadCloser, error) {
				if e := os.Chmod(c.Root, 0500); e != nil {
					return nil, e
				}
				return nil, io.ErrUnexpectedEOF
			}
			s.Inputs["power"] = src
			failed, e := r.Prepare(t.Context(), s)
			must(t, os.Chmod(c.Root, 0700))
			if failed != nil || !errors.Is(e, io.ErrUnexpectedEOF) || !errors.Is(e, unix.EACCES) {
				t.Fatal(failed, e)
			}
			list, e := r.List(t.Context())
			must(t, e)
			if len(list) != 0 {
				t.Fatal(list)
			}
			if mode != "same" {
				must(t, r.Close())
				r = open(t, c)
			}
			if mode == "known" {
				keys, e := filepath.Glob(c.Root + "/[a-z2-7]*")
				must(t, e)
				if len(keys) != 1 {
					t.Fatal(keys)
				}
				assertSettled(t, r, c, filepath.Base(keys[0]))
				return
			}
			p := cleanupTarget(t, r, "preparing", spec(idle))
			noRoom(t, r, spec(idle))
			must(t, r.Cleanup(p.Key()))
			next := cleanupTarget(t, r, "preparing", spec(idle))
			must(t, r.Cleanup(p.Key()))
			noRoom(t, r, spec(idle))
			must(t, r.Cleanup(next.Key()))
		})
	}
}

// TestCleanupEvidence 在本轮专用根中替换证据或目录，任何冲突均须保留新结果。
func TestCleanupEvidence(t *testing.T) {
	for _, mode := range []string{"corrupt", "record-link", "directory-link", "replacement", "other-root", "orphan"} {
		t.Run(mode, func(t *testing.T) {
			c := tiny(t)
			r := open(t, c)
			k := cleanupTarget(t, r, "preparing", spec(idle)).Key()
			restrictCleanup(t, c.Root, k, unix.LANDLOCK_ACCESS_FS_REMOVE_DIR, func() error { return r.Cleanup(k) })
			record := cleanupPath(c, k)
			dir := filepath.Join(c.Root, k)
			outside := t.TempDir()
			result := filepath.Join(outside, "result")
			data, e := os.ReadFile(record)
			must(t, e)
			switch mode {
			case "corrupt":
				data[len(data)-1] ^= 1
				must(t, os.WriteFile(record, data, 0600))
			case "record-link":
				copy := filepath.Join(outside, "copy")
				must(t, os.Rename(record, copy))
				must(t, os.Symlink(copy, record))
			case "directory-link", "replacement":
				must(t, os.Rename(dir, filepath.Join(outside, "old")))
				if mode == "directory-link" {
					must(t, os.Symlink(outside, dir))
				} else {
					must(t, os.Mkdir(dir, 0700))
					result = filepath.Join(dir, "new-result")
				}
			case "other-root":
				other := tiny(t)
				second := open(t, other)
				must(t, second.Close())
				must(t, os.WriteFile(cleanupPath(other, k), data, 0600))
				if foreign, e := rt.New(t.Context(), other); e == nil {
					foreign.Close()
					t.Fatal("接管其他根的清理记录")
				}
				assertSettled(t, r, c, k)
				return
			case "orphan":
				must(t, os.Rename(record, filepath.Join(outside, "saved")))
			}
			must(t, os.WriteFile(result, []byte("keep"), 0600))
			if r.Cleanup(k) == nil {
				t.Fatal("错误证据被接受")
			}
			noRoom(t, r, spec(idle))
			must(t, r.Close())
			if next, e := rt.New(t.Context(), c); e == nil {
				next.Close()
				t.Fatal("重算未拒绝异常证据")
			}
			b, e := os.ReadFile(result)
			if e != nil || string(b) != "keep" {
				t.Fatal("误删结果", e)
			}
		})
	}
}

// TestCleanupConflict 删除失败后出现同标签候选，不能沿用上次的引擎核验。
func TestCleanupConflict(t *testing.T) {
	c := tiny(t)
	r := open(t, c)
	k := cleanupTarget(t, r, "removed", spec(idle)).Key()
	restrictCleanup(t, c.Root, k, unix.LANDLOCK_ACCESS_FS_REMOVE_DIR, func() error { return r.Cleanup(k) })
	t.Run("foreign", func(t *testing.T) {
		replacement(t, engine(t), k, map[string]string{"org.opengmp.runtime.key": k, "org.opengmp.runtime.owner": "other"})
		if !errors.Is(r.Cleanup(k), rt.ErrUnsafe) {
			t.Fatal("未拒绝冲突")
		}
		noRoom(t, r, spec(idle))
	})
	assertSettled(t, r, c, k)
}
