package compute

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	proc "os/exec"
	"path/filepath"
	"strings"
	"testing"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"golang.org/x/sys/unix"
)

func snap(t *testing.T, path string) string {
	var s strings.Builder
	must(t, filepath.Walk(path, func(p string, i os.FileInfo, e error) error {
		if e != nil {
			return e
		}
		fmt.Fprint(&s, p, i.Mode())
		if i.Mode().IsRegular() {
			b, e := os.ReadFile(p)
			if e != nil {
				return e
			}
			fmt.Fprintf(&s, "%x", sha256.Sum256(b))
		}
		return nil
	}))
	return s.String()
}

// TestCleanupMatrix 按句柄阶段和重试方式验证八个故障点及预算结算。
func TestCleanupMatrix(t *testing.T) {
	for _, phase := range []string{"preparing", "removed"} {
		for _, step := range []string{"chmod", "landlock", "linkat", "file", "before", "partial", "directory", "after"} {
			for _, mode := range []string{"same", "restart"} {
				t.Run(phase+"/"+step+"/"+mode, func(t *testing.T) {
					c := tiny(t)
					r := open(t, c)
					s := spec(idle)
					p := cleanupTarget(t, r, phase, s)
					k := p.Key()
					dir := filepath.Join(c.Root, k)
					rec := cleanupPath(c, k)
					before := snap(t, dir)
					removed, _ := os.ReadFile(dir + "/removed")
					if phase == "removed" && len(removed) != 64 {
						t.Fatal("id")
					}
					orig, _ := os.ReadDir(dir)
					run := func() error { return r.Cleanup(k) }
					var e error
					switch step {
					case "chmod":
						must(t, os.Chmod(c.Root, 0500))
						e = run()
						must(t, os.Chmod(c.Root, 0700))
						if !errors.Is(e, unix.EACCES) {
							t.Fatal(e)
						}
					case "landlock":
						restrictCleanup(t, c.Root, k, unix.LANDLOCK_ACCESS_FS_REMOVE_DIR, func() error { e = run(); return e })
					default:
						e = interruptCleanup(t, dir, len(orig), step, false, run)
					}
					if step != "chmod" && step != "landlock" && !errors.Is(e, unix.EIO) {
						t.Fatal(e)
					}
					entries, de := os.ReadDir(dir)
					b, re := os.ReadFile(rec)
					t.Logf("first=%v entries=%d dirGone=%v record=%d", e, len(entries), os.IsNotExist(de), len(b))
					if step == "directory" || step == "after" {
						if !os.IsNotExist(de) {
							t.Fatal(de)
						}
					} else {
						must(t, de)
					}
					if step == "after" || step == "chmod" || step == "file" || step == "linkat" {
						if !os.IsNotExist(re) {
							t.Fatal(re)
						}
					} else {
						must(t, re)
						var m struct {
							Bytes, Files int
							Key          string
							RemovedID    string
						}
						must(t, json.Unmarshal(b[:len(b)-32], &m))
						if m.Bytes != 4 || m.Files != 2 || m.Key != k || m.RemovedID != string(removed) {
							t.Fatal(m)
						}
					}
					switch step {
					case "partial":
						if len(entries) == 0 || len(entries) >= len(orig) {
							t.Fatal(entries)
						}
					case "landlock":
						if len(entries) != 0 {
							t.Fatal(entries)
						}
					case "directory", "after":
					default:
						if snap(t, dir) != before {
							t.Fatal("changed")
						}
					}
					noRoom(t, r, s)
					if _, e := p.Create(t.Context()); e == nil {
						t.Fatal("replay")
					}
					if step == "after" && mode == "same" {
						for range 2 {
							if !errors.Is(interruptCleanup(t, dir, 0, "file", false, run), unix.EIO) {
								t.Fatal("early")
							}
							noRoom(t, r, s)
						}
					}

					if mode == "restart" {
						must(t, r.Close())
						if step == "after" {
							err := interruptCleanup(t, dir, 0, "file", false, func() error {
								x, e := rt.New(t.Context(), c)
								if x != nil {
									x.Close()
								}
								return e
							})
							if !errors.Is(err, unix.EIO) {
								t.Fatal(err)
							}
						}
						r = open(t, c)
						if step != "after" {
							noRoom(t, r, s)
						} else {
							a := cleanupTarget(t, r, "preparing", s)
							must(t, run())
							noRoom(t, r, s)
							must(t, r.Cleanup(a.Key()))
						}
					}
					assertSettled(t, r, c, k)
					a := cleanupTarget(t, r, "preparing", s)
					must(t, run())
					noRoom(t, r, s)
					must(t, r.Close())
					r = open(t, c)
					must(t, run())
					noRoom(t, r, s)
					must(t, r.Cleanup(a.Key()))
					assertSettled(t, r, c, k)
				})
			}
		}
	}
}

// 清理按顺序同步记录文件、记录目录项、目标消失和记录消失。
// 部分删除以实际目录项减少为屏障，后续删除持续失败。
func interruptCleanup(t *testing.T, dir string, total int, step string, crash bool, run func() error) error {
	n := map[string]int{"file": 1, "before": 2, "directory": 3, "after": 4}[step]
	return intercept(t, run, func(c prepareCall) bool {
		hit := false
		switch c.Number {
		case unix.SYS_FSYNC:
			n--
			hit = n == 0
		case unix.SYS_LINKAT:
			hit = step == "linkat"
		case unix.SYS_UNLINKAT:
			if step == "partial" {
				entries, e := os.ReadDir(dir)
				must(t, e)
				hit = len(entries) < total
			}
		}
		if hit && crash {
			os.Exit(78)
		}
		return hit
	}, unix.SYS_FSYNC, unix.SYS_LINKAT, unix.SYS_UNLINKAT)
}

// TestCleanupCrash 在清理的四个持久化窗口中断子进程并重连。
func TestCleanupCrash(t *testing.T) {
	if key := os.Getenv("B1_CRASH_KEY"); key != "" {
		var c rt.Config
		must(t, json.NewDecoder(os.Stdin).Decode(&c))
		r, e := rt.New(t.Context(), c)
		must(t, e)
		dir := filepath.Join(c.Root, key)
		entries, e := os.ReadDir(dir)
		must(t, e)
		t.Fatal(interruptCleanup(t, dir, len(entries), os.Getenv("B1_FAILURE"), true, func() error { return r.Cleanup(key) }))
	}
	for _, phase := range []string{"preparing", "removed"} {
		for _, step := range []string{"before", "partial", "directory", "after"} {
			t.Run(phase+"/"+step, func(t *testing.T) {
				c := tiny(t)
				r := open(t, c)
				s := spec(idle)
				k := cleanupTarget(t, r, phase, s).Key()
				must(t, r.Close())
				b, e := json.Marshal(c)
				must(t, e)
				cmd := proc.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCleanupCrash$")
				cmd.Env = append(os.Environ(), "B1_CRASH_KEY="+k, "B1_FAILURE="+step)
				cmd.Stdin = strings.NewReader(string(b))
				out, e := cmd.CombinedOutput()
				var x *proc.ExitError
				if !errors.As(e, &x) || x.ExitCode() != 78 {
					t.Fatal(e, string(out))
				}
				entries, de := os.ReadDir(filepath.Join(c.Root, k))
				_, re := os.Stat(cleanupPath(c, k))
				t.Log("exit=78", len(entries), os.IsNotExist(de), os.IsNotExist(re))
				if os.IsNotExist(de) != (step == "after" || step == "directory") || os.IsNotExist(re) != (step == "after") {
					t.Fatal(de, re)
				}
				r = open(t, c)
				if step != "after" {
					noRoom(t, r, s)
				} else {
					a := cleanupTarget(t, r, "preparing", s)
					must(t, r.Cleanup(k))
					noRoom(t, r, s)
					must(t, r.Cleanup(a.Key()))
				}
				assertSettled(t, r, c, k)
			})
		}
	}
}
