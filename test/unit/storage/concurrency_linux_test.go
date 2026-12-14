package storage_test

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/storage"
)

// TestConcurrentObjects 验证不同标识可独立写入，同一标识只有一个胜者。
func TestConcurrentObjects(t *testing.T) {
	path := root(t)
	s := local(t, path)
	ctx := t.Context()
	k := key()
	winners := make(chan string, 16)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 16 {
		data := fmt.Sprint(i)
		wg.Go(func() {
			<-start
			own := key()
			if _, err := s.Put(ctx, own, strings.NewReader(data)); err != nil {
				t.Error(err)
				return
			}
			_, err := s.Put(ctx, k, strings.NewReader(data))
			if err == nil {
				winners <- data
			} else if !errors.Is(err, storage.ErrExists) {
				t.Error(err)
			}
			r, err := s.Open(ctx, own)
			if err != nil {
				t.Error(err)
				return
			}
			checkStream(t, r, data)
		})
	}
	close(start)
	wg.Wait()
	if len(winners) != 1 {
		t.Fatalf("got %d winners", len(winners))
	}
	data := <-winners
	if read(t, s, k) != data {
		t.Fatal("winner overwritten")
	}
	emptyTemp(t, path)

	race := make(chan struct{})
	var ready sync.WaitGroup
	ready.Add(32)
	for range 32 {
		wg.Go(func() {
			r, err := s.Open(ctx, k)
			ready.Done()
			if err != nil {
				t.Error(err)
				return
			}
			<-race
			checkStream(t, r, data)
		})
	}
	// 等所有读者都打开后再删除，另外一组查找和删除直接竞争。
	ready.Wait()
	for range 32 {
		wg.Go(func() {
			<-race
			r, err := s.Open(ctx, k)
			if err == nil {
				checkStream(t, r, data)
			} else if !errors.Is(err, storage.ErrNotFound) {
				t.Error(err)
			}
			info, err := s.Stat(ctx, k)
			if err == nil && info.Size != int64(len(data)) || err != nil && !errors.Is(err, storage.ErrNotFound) {
				t.Errorf("stat: %+v, %v", info, err)
			}
		})
	}
	close(race)
	must(t, s.Delete(ctx, k))
	wg.Wait()
	absent(t, s, k)
}

func checkStream(t *testing.T, r io.ReadCloser, want string) {
	t.Helper()
	data, err := io.ReadAll(r)
	if err = errors.Join(err, r.Close()); err != nil || string(data) != want {
		t.Errorf("read %q, %v, want %q", data, err, want)
	}
}

// TestCloseWaits 验证未完成的写入不可见，关闭期间不会提前释放独占权。
func TestCloseWaits(t *testing.T) {
	path, k := root(t), key()
	s := local(t, path)
	blocked, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	done := make(chan error, 1)
	go func() {
		_, err := s.Put(t.Context(), k, io.MultiReader(strings.NewReader("prefix"), readerFunc(func(p []byte) (int, error) {
			close(blocked)
			<-resume
			return copy(p, "suffix"), io.EOF
		})))
		done <- err
	}()
	select {
	case <-blocked:
	case err := <-done:
		t.Fatalf("unexpected early return: %v", err)
	}
	absent(t, s, k)
	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	select {
	case err := <-closed:
		t.Fatalf("early close: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	_, err := storage.NewLocal(path)
	wantError(t, err, storage.ErrBusy)
	release()
	must(t, <-done)
	must(t, <-closed)
	if read(t, local(t, path), k) != "prefixsuffix" {
		t.Fatal("partial content")
	}
}
