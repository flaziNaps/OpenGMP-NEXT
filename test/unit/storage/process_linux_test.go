package storage_test

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/storage"
)

// TestCrashRecovery 在子进程写入一半时强制终止，检查锁、临时文件和已发布对象。
func TestCrashRecovery(t *testing.T) {
	if path := os.Getenv("OGMP_CRASH_ROOT"); path != "" {
		s := local(t, path)
		_, err := s.Put(t.Context(), os.Getenv("OGMP_CRASH_KEY"), strings.NewReader("durable"))
		must(t, err)
		_, err = s.Put(t.Context(), key(), io.MultiReader(strings.NewReader("partial"), readerFunc(func([]byte) (int, error) {
			fmt.Println("ready")
			return os.Stdin.Read(make([]byte, 1))
		})))
		t.Fatalf("expected process termination, got %v", err)
	}
	path, k := root(t), key()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCrashRecovery$")
	cmd.Env = append(os.Environ(), "OGMP_CRASH_ROOT="+path, "OGMP_CRASH_KEY="+k)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	must(t, err)
	defer in.Close()
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "ready\n" {
		t.Fatalf("child: %q %v", line, err)
	}
	_, err = storage.NewLocal(path)
	wantError(t, err, storage.ErrBusy)
	must(t, cmd.Process.Kill())
	if cmd.Wait() == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatal("unexpected child status")
	}
	entries, err := os.ReadDir(path + "/tmp")
	must(t, err)
	if len(entries) != 1 {
		t.Fatalf("expected one interrupted write, got %v", entries)
	}
	s := local(t, path)
	emptyTemp(t, path)
	if read(t, s, k) != "durable" {
		t.Fatal("lost published object")
	}
	must(t, s.Close())
	local(t, path)
	emptyTemp(t, path)
}

// TestDirectorySyncFailure 在独立进程中将目录描述符替换为同目录的 O_PATH 描述符。
// 相对路径操作仍然有效，但真实 fsync 返回 EBADF，无需在生产代码注入钩子。
func TestDirectorySyncFailure(t *testing.T) {
	dir := os.Getenv("OGMP_SYNC_FAILURE")
	if dir == "" {
		for _, target := range []string{"objects", "tmp"} {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDirectorySyncFailure$")
			cmd.Env = append(os.Environ(), "OGMP_SYNC_FAILURE="+target)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v %s", target, err, out)
			}
		}
		return
	}
	path, k := root(t), key()
	s := local(t, path)
	target := filepath.Join(path, dir)
	entries, err := os.ReadDir("/proc/self/fd")
	must(t, err)
	found := false
	for _, entry := range entries {
		p, err := os.Readlink("/proc/self/fd/" + entry.Name())
		if err != nil || p != target {
			continue
		}
		fd, err := strconv.Atoi(entry.Name())
		must(t, err)
		replacement, err := unix.Open(target, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		must(t, err)
		must(t, unix.Dup3(replacement, fd, unix.O_CLOEXEC))
		must(t, unix.Close(replacement))
		found = true
		break
	}
	if !found {
		t.Fatal("directory descriptor missing")
	}
	r, err := s.Put(t.Context(), k, strings.NewReader("full"))
	wantError(t, err, unix.EBADF)
	if r.Key != k || r.Size != 4 || read(t, s, k) != "full" || !strings.Contains(err.Error(), k) {
		t.Fatalf("lost publication: %+v %v", r, err)
	}
	if dir == "objects" {
		wantError(t, err, storage.ErrUncertain)
		if errors.Is(err, storage.ErrCleanup) {
			t.Fatal("unexpected cleanup error")
		}
		wantError(t, s.Delete(t.Context(), k), storage.ErrUncertain)
		absent(t, s, k)
	} else {
		wantError(t, err, storage.ErrCleanup)
		if errors.Is(err, storage.ErrUncertain) {
			t.Fatal("unexpected durability error")
		}
	}
}
