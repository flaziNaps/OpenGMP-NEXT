// Package storage_test 通过公开接口和真实 Linux 目录验证存储契约。
package storage_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"uuid"

	"golang.org/x/sys/unix"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/storage"
)

func key() string { return uuid.NewV4().String() }

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantError(t testing.TB, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func local(t testing.TB, path string) *storage.Local {
	t.Helper()
	s, err := storage.NewLocal(path)
	must(t, err)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func root(t testing.TB) string { return filepath.Join(t.TempDir(), "nested", "store") }

func read(t testing.TB, s storage.Storage, k string) string {
	t.Helper()
	r, err := s.Open(t.Context(), k)
	must(t, err)
	return contents(t, r)
}

func contents(t testing.TB, r io.ReadCloser) string {
	t.Helper()
	data, err := io.ReadAll(r)
	must(t, errors.Join(err, r.Close()))
	return string(data)
}

func absent(t testing.TB, s storage.Storage, k string) {
	t.Helper()
	_, err := s.Open(t.Context(), k)
	wantError(t, err, storage.ErrNotFound)
	_, err = s.Stat(t.Context(), k)
	wantError(t, err, storage.ErrNotFound)
}

func emptyTemp(t testing.TB, path string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(path, "tmp"))
	must(t, err)
	if len(entries) != 0 {
		t.Fatalf("leftover entries: %v", entries)
	}
}

func allErrors(t testing.TB, s storage.Storage, k string, want error) {
	t.Helper()
	ctx := t.Context()
	_, err := s.Put(ctx, k, strings.NewReader("x"))
	wantError(t, err, want)
	_, err = s.Open(ctx, k)
	wantError(t, err, want)
	_, err = s.Stat(ctx, k)
	wantError(t, err, want)
	wantError(t, s.Delete(ctx, k), want)
}

// TestLifecycle 验证空文件、二进制对象及重启后的完整生命周期。
func TestLifecycle(t *testing.T) {
	ctx := t.Context()
	for _, data := range []string{"", "\x00\xffhello\x00"} {
		path, k := root(t), key()
		s := local(t, path)
		_, err := storage.NewLocal(path)
		wantError(t, err, storage.ErrBusy)
		absent(t, s, k)
		got, err := s.Put(ctx, k, strings.NewReader(data))
		must(t, err)
		want := storage.Result{Key: k, Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(data)))}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
		info, err := s.Stat(ctx, k)
		must(t, err)
		if info.Size != want.Size || read(t, s, k) != data {
			t.Fatal("incorrect size or data")
		}
		_, err = s.Put(ctx, k, strings.NewReader("replacement"))
		wantError(t, err, storage.ErrExists)
		emptyTemp(t, path)
		must(t, s.Close())
		allErrors(t, s, k, storage.ErrClosed)
		s = local(t, path)
		if read(t, s, k) != data {
			t.Fatal("content changed after restart")
		}
		r, err := s.Open(ctx, k)
		must(t, err)
		must(t, s.Delete(ctx, k))
		must(t, s.Delete(ctx, k))
		absent(t, s, k)
		must(t, s.Close())
		if contents(t, r) != data {
			t.Fatal("open stream changed")
		}
		absent(t, local(t, path), k)
	}
}

// TestUnsafeEntries 验证非法标识、非普通文件和外部链接不会被读取或删除。
func TestUnsafeEntries(t *testing.T) {
	path := root(t)
	s := local(t, path)
	id := "abcdef01-2345-4789-abcd-ef0123456789"
	outside := filepath.Join(t.TempDir(), id)
	must(t, os.WriteFile(outside, []byte("safe"), 0600))
	for _, k := range []string{"", ".", "../" + id, outside, "tmp/" + id, id + "\x00", strings.ToUpper(id), strings.ReplaceAll(id, "-", ""), "{" + id + "}", uuid.Nil().String(), uuid.NewV7().String(), strings.Replace(id, "-abcd", "-0bcd", 1)} {
		allErrors(t, s, k, storage.ErrInvalidKey)
	}
	must(t, os.WriteFile(filepath.Join(path, "tmp", id), []byte("partial"), 0600))
	absent(t, s, id)
	for _, makeEntry := range []func(string) error{
		func(p string) error { return os.Symlink(outside, p) },
		func(p string) error { return os.Link(outside, p) },
		func(p string) error { return unix.Mkfifo(p, 0600) },
		func(p string) error { return os.Mkdir(p, 0700) },
	} {
		k := key()
		p := filepath.Join(path, "objects", k)
		must(t, makeEntry(p))
		_, err := s.Open(t.Context(), k)
		wantError(t, err, storage.ErrUnsafe)
		_, err = s.Stat(t.Context(), k)
		wantError(t, err, storage.ErrUnsafe)
		wantError(t, s.Delete(t.Context(), k), storage.ErrUnsafe)
		_, err = os.Lstat(p)
		must(t, err)
	}
	data, err := os.ReadFile(outside)
	must(t, err)
	if string(data) != "safe" {
		t.Fatal("external content changed")
	}
}

// TestInitialization 验证路径、目录权限和恢复失败时的锁释放。
func TestInitialization(t *testing.T) {
	path := root(t)
	outside := t.TempDir()
	must(t, os.MkdirAll(path, 0700))
	must(t, os.Symlink(outside, path+"/tmp"))
	must(t, os.Symlink(outside, path+"/link"))
	for _, p := range []string{"", "/", "relative", path + "/../x", path + "/link/sub", path} {
		_, err := storage.NewLocal(p)
		wantError(t, err, storage.ErrInit)
		if len(p) > 1 && strings.Contains(err.Error(), p) {
			t.Fatal("path exposed")
		}
	}
	must(t, os.Remove(path+"/tmp"))
	must(t, os.Chmod(path, 0755))
	_, err := storage.NewLocal(path)
	wantError(t, err, storage.ErrUnsafe)
	must(t, os.Chmod(path, 0700))
	must(t, os.Mkdir(path+"/tmp", 0700))
	bad := path + "/tmp/put-" + key()
	must(t, os.Mkdir(bad, 0700))
	_, err = storage.NewLocal(path)
	wantError(t, err, storage.ErrCleanup)
	must(t, os.Remove(bad))
	must(t, os.Symlink(outside, bad))
	must(t, os.WriteFile(path+"/objects/unknown", nil, 0600))
	local(t, path)
	emptyTemp(t, path)
	_, err = os.Stat(path + "/objects/unknown")
	must(t, err)
	_, err = os.Stat(outside)
	must(t, err)
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// TestAbort 验证输入失败、开始前取消、块间取消和流结束时取消。
func TestAbort(t *testing.T) {
	path := root(t)
	s := local(t, path)
	for _, stage := range []string{"before", "during", "end", "error"} {
		ctx, cancel := context.WithCancel(t.Context())
		if stage == "before" {
			cancel()
		}
		k := key()
		src := io.MultiReader(strings.NewReader("partial"), readerFunc(func(p []byte) (int, error) {
			if stage == "error" {
				return 0, io.ErrUnexpectedEOF
			}
			cancel()
			if stage == "end" {
				return 0, io.EOF
			}
			return copy(p, "more"), nil
		}))
		r, err := s.Put(ctx, k, src)
		cancel()
		if stage == "error" {
			wantError(t, err, io.ErrUnexpectedEOF)
		} else {
			wantError(t, err, context.Canceled)
		}
		if r.Key != "" {
			t.Fatal("unexpected publication")
		}
		absent(t, s, k)
		emptyTemp(t, path)
	}
}

// TestCleanupFailure 验证临时目录项异常消失时仍保留输入流的原始错误。
func TestCleanupFailure(t *testing.T) {
	path, k := root(t), key()
	s := local(t, path)
	result, err := s.Put(t.Context(), k, readerFunc(func([]byte) (int, error) {
		entries, err := os.ReadDir(path + "/tmp")
		must(t, err)
		if len(entries) != 1 {
			t.Fatalf("temporary files: %v", entries)
		}
		must(t, os.Remove(filepath.Join(path, "tmp", entries[0].Name())))
		return 0, io.ErrUnexpectedEOF
	}))
	wantError(t, err, storage.ErrCleanup)
	wantError(t, err, io.ErrUnexpectedEOF)
	if result.Key != "" {
		t.Fatalf("unexpected result: %+v", result)
	}
	absent(t, s, k)
}
