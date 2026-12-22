package compute

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"golang.org/x/sys/unix"
)

// Linux seccomp_notif 和 seccomp_notif_resp。仅监听本次 Prepare 的线程及其创建子进程。
type prepareCall struct {
	ID                       uint64
	TID, Flags, Number, Arch uint32
	IP                       uint64
	Args                     [6]uint64
}

type prepareReply struct {
	ID, Value uint64
	Error     int32
	Flags     uint32
}

// 在真正执行系统调用前暂停，由测试决定放行还是返回 EIO。
func interceptPrepare(t *testing.T, r rt.Runtime, fail func(prepareCall) bool, numbers ...uint32) error {
	t.Helper()
	listener := make(chan int)
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		code := []unix.SockFilter{{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS}}
		for _, nr := range numbers {
			code = append(code, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: nr, Jf: 1}, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_USER_NOTIF})
		}
		code = append(code, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW})
		prog := unix.SockFprog{Len: uint16(len(code)), Filter: &code[0]}
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			done <- err
			return
		}
		fd, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_NEW_LISTENER, uintptr(unsafe.Pointer(&prog)))
		if errno != 0 {
			done <- errno
			return
		}
		listener <- int(fd)
		p, err := r.Prepare(t.Context(), spec(idle))
		if p != nil {
			err = fmt.Errorf("意外交付 %s：%w", p.Key(), err)
		}
		done <- err
	}()
	var fd int
	select {
	case err := <-done:
		return err
	case fd = <-listener:
	}
	defer unix.Close(fd)
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for {
		select {
		case err := <-done:
			return err
		default:
		}
		n, err := unix.Poll(poll, 50)
		if err == unix.EINTR {
			continue
		}
		must(t, err)
		// 受限线程退出后会收到 POLLHUP，此时再接收通知会永久等待。
		if n == 0 || poll[0].Revents&unix.POLLIN == 0 {
			continue
		}
		var call prepareCall
		_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SECCOMP_IOCTL_NOTIF_RECV, uintptr(unsafe.Pointer(&call)))
		if errno == unix.EINTR || errno == unix.ENOENT {
			continue
		}
		if errno != 0 {
			t.Fatal(errno)
		}
		reply := prepareReply{ID: call.ID, Flags: unix.SECCOMP_USER_NOTIF_FLAG_CONTINUE}
		if fail(call) {
			reply.Flags = 0
			reply.Error = -int32(unix.EIO)
		}
		_, _, errno = unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SECCOMP_IOCTL_NOTIF_SEND, uintptr(unsafe.Pointer(&reply)))
		if errno != 0 && errno != unix.ENOENT {
			t.Fatal(errno)
		}
	}
}

func slotState(t *testing.T, path string) string {
	t.Helper()
	var st unix.Statx_t
	must(t, unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BASIC_STATS|unix.STATX_BTIME, &st))
	state := fmt.Sprint(st.Ino, st.Btime, st.Mode, st.Ctime)
	for _, name := range []string{"system.posix_acl_access", "system.posix_acl_default", "user.original", "user.opengmp.prepare"} {
		var buf [4096]byte
		n, e := unix.Getxattr(path, name, buf[:])
		if e == unix.ENODATA {
			continue
		}
		must(t, e)
		state += fmt.Sprintf(" %s=%x", name, buf[:n])
	}
	entries, e := os.ReadDir(path)
	must(t, e)
	for _, entry := range entries {
		b, e := os.ReadFile(filepath.Join(path, entry.Name()))
		must(t, e)
		state += entry.Name() + string(b)
	}
	return state
}

// TestPrepareBirth 在 mkdirat 完成后、首次打开前换入同账号的外部目录。
func TestPrepareBirth(t *testing.T) {
	for _, mode := range []string{"empty", "keep", "attribute", "both"} {
		t.Run(mode, func(t *testing.T) {
			c := tiny(t)
			r := open(t, c)
			slot := filepath.Join(c.Root, ".prepare")
			var before string
			e := interceptPrepare(t, r, func(call prepareCall) bool {
				if before != "" {
					return false
				}
				must(t, os.Rename(slot, c.Root+".original"))
				must(t, os.Mkdir(slot, 0700))
				if mode == "attribute" || mode == "both" {
					must(t, unix.Setxattr(slot, "user.original", []byte("external"), 0))
				}
				if mode == "keep" || mode == "both" {
					must(t, os.WriteFile(filepath.Join(slot, "keep"), []byte("keep"), 0600))
				}
				before = slotState(t, slot)
				return false
			}, unix.SYS_OPENAT2)
			if before == "" || !errors.Is(e, rt.ErrUnsafe) || before != slotState(t, slot) {
				t.Fatal(before, e)
			}
			must(t, r.Close())
			x, e := rt.New(t.Context(), c)
			if x != nil {
				x.Close()
			}
			if !errors.Is(e, rt.ErrUnsafe) || before != slotState(t, slot) {
				t.Fatal("重连改变原件", e)
			}
			t.Log(before, e)
		})
	}
}

// TestPrepareOpenFailure 覆盖仅首次打开失败、父子持续失败和无读权限的默认 ACL。
func TestPrepareOpenFailure(t *testing.T) {
	for _, mode := range []string{"once", "continuous", "acl"} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/restart=%t", mode, restart), func(t *testing.T) {
				c := tiny(t)
				r := open(t, c)
				switch mode {
				case "once":
					calls := 0
					e := interceptPrepare(t, r, func(call prepareCall) bool { calls++; return calls == 1 }, unix.SYS_OPENAT2)
					if calls < 2 || !errors.Is(e, unix.EIO) {
						t.Fatal(calls, e)
					}
				case "continuous":
					failPrepare(t, r, unix.SYS_OPENAT2)
				case "acl":
					const name = "system.posix_acl_default"
					acl := []byte{2, 0, 0, 0, 1, 0, 3, 0, 255, 255, 255, 255, 4, 0, 0, 0, 255, 255, 255, 255, 32, 0, 0, 0, 255, 255, 255, 255}
					must(t, unix.Setxattr(c.Root, name, acl, 0))
					p, e := r.Prepare(t.Context(), spec(idle))
					if p != nil || !errors.Is(e, unix.EACCES) {
						t.Fatal(e)
					}
					if _, e := os.Lstat(filepath.Join(c.Root, ".prepare")); !os.IsNotExist(e) {
						t.Fatal("遗留槽位", e)
					}
					buf := make([]byte, len(acl))
					_, e = unix.Getxattr(c.Root, name, buf)
					must(t, e)
					if !bytes.Equal(acl, buf) {
						t.Fatal("默认 ACL 改变")
					}
					must(t, unix.Removexattr(c.Root, name))
				}
				if restart {
					must(t, r.Close())
					r = open(t, c)
				}
				for range 2 {
					p := cleanupTarget(t, r, "preparing", spec(idle))
					noRoom(t, r, spec(idle))
					must(t, r.Cleanup(p.Key()))
					must(t, r.Close())
					r = open(t, c)
				}
			})
		}
	}
}

// TestPrepareCloseResponsibility 依次阻断撤销后的同步、补偿写入与清理凭据同步。
func TestPrepareCloseResponsibility(t *testing.T) {
	for _, mode := range []string{"same", "new", "retryClose"} {
		t.Run(mode, func(t *testing.T) {
			c := tiny(t)
			c.Stage.TotalBytes = 8
			c.Stage.TotalFiles = 4
			r := open(t, c)
			other := cleanupTarget(t, r, "preparing", spec(idle))
			var target string
			step := 0
			e := interceptPrepare(t, r, func(call prepareCall) bool {
				path, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%d", call.TID, call.Args[0]))
				must(t, err)
				switch step {
				case 0:
					if call.Number != unix.SYS_FSYNC || filepath.Dir(path) != c.Root || strings.HasPrefix(filepath.Base(path), ".") {
						return false
					}
					var b [4096]byte
					n, err := unix.Getxattr(path, "user.opengmp.prepare", b[:])
					must(t, err)
					var p struct{ Unclaimed bool }
					must(t, json.Unmarshal(b[:n-32], &p))
					if p.Unclaimed {
						return false
					}
					target = path
				case 1:
					if call.Number != unix.SYS_FSETXATTR || path != target {
						return false
					}
				case 2:
					if call.Number != unix.SYS_FSYNC || !strings.HasSuffix(path, " (deleted)") {
						return false
					}
				default:
					return false
				}
				step++
				t.Log(step, call.Number, path)
				return true
			}, unix.SYS_FSYNC, unix.SYS_FSETXATTR)
			if step != 3 || !errors.Is(e, unix.EIO) || strings.Count(e.Error(), unix.EIO.Error()) != 3 {
				t.Fatal(step, e)
			}
			if mode == "retryClose" {
				must(t, os.Chmod(c.Root, 0500))
				e = r.Close()
				must(t, os.Chmod(c.Root, 0700))
				if !errors.Is(e, unix.EACCES) {
					t.Fatal(e)
				}
				x, e := rt.New(t.Context(), c)
				if x != nil {
					x.Close()
				}
				if !errors.Is(e, rt.ErrBusy) {
					t.Fatal(e)
				}
			}
			if mode != "same" {
				must(t, r.Close())
				r = open(t, c)
			}
			p := cleanupTarget(t, r, "preparing", spec(idle))
			noRoom(t, r, spec(idle))
			must(t, r.Cleanup(p.Key()))
			keys, e := r.PreparedKeys()
			must(t, e)
			if len(keys) != 1 || keys[0] != other.Key() {
				t.Fatal(keys)
			}
			must(t, r.Cleanup(other.Key()))
		})
	}
}
