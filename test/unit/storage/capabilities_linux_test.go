package storage_test

import (
	"io"
	"strings"
	"testing"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/storage"
)

// TestFileCapabilities 检查配对、独立读取句柄、可用空间及关闭语义。
func TestFileCapabilities(t *testing.T) {
	p, id, k := root(t), key(), key()
	s := local(t, p)
	wantError(t, s.Bind(id, false), storage.ErrNotFound)
	must(t, s.Bind(id, true))
	wantError(t, s.Bind(key(), true), storage.ErrBusy)
	free, err := s.Available()
	must(t, err)
	if free <= 0 {
		t.Fatal(free)
	}
	_, err = s.Put(t.Context(), k, strings.NewReader("abcdef"))
	must(t, err)
	r, err := s.OpenSeek(t.Context(), k)
	must(t, err)
	must(t, s.Delete(t.Context(), k))
	_, err = r.Seek(-2, io.SeekEnd)
	must(t, err)
	if contents(t, r) != "ef" {
		t.Fatal("seek")
	}
	_, err = s.OpenSeek(t.Context(), "../x")
	wantError(t, err, storage.ErrInvalidKey)
	must(t, s.Close())
	_, err = s.Available()
	wantError(t, err, storage.ErrClosed)
	s = local(t, p)
	wantError(t, s.Bind(key(), false), storage.ErrUnsafe)
	must(t, s.Bind(id, false))
}
