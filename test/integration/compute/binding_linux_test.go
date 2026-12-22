package compute

import (
	"errors"
	"runtime"
	"testing"
	"unsafe"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"golang.org/x/sys/unix"
)

// Linux seccomp_notif 和 seccomp_notif_resp。仅监听本次调用的专用线程。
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
func intercept(t *testing.T, run func() error, fail func(prepareCall) bool, numbers ...uint32) error {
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
		done <- run()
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

func failPrepare(t *testing.T, r rt.Runtime, nr uint32) {
	t.Helper()
	err := intercept(t, func() error { _, e := r.Prepare(t.Context(), spec(idle)); return e }, func(prepareCall) bool { return true }, nr)
	if !errors.Is(err, unix.EIO) {
		t.Fatal(err)
	}
}
