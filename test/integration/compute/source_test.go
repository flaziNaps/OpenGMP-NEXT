package compute

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"golang.org/x/sys/unix"
)

func TestStreamTree(t *testing.T) {
	c := config(t)
	c.Stage.TotalFiles = 5
	r := open(t, c)
	s := spec(idle)
	src := rt.Source{Size: 3, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("abc"))), Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("abc")), nil }}
	s.ModelStreams = map[string]rt.Source{"src/n/x": src}
	for _, bad := range []string{"../x", "power/a", "src/n", "/x", "a//b"} {
		s.ModelStreams[bad] = src
		if _, e := r.Create(t.Context(), s); e == nil {
			t.Fatal("invalid path")
		}
		delete(s.ModelStreams, bad)
	}
	corrupt := src
	corrupt.Size = 2
	s.ModelStreams["src/n/x"] = corrupt
	if _, e := r.Create(t.Context(), s); e == nil {
		t.Fatal("overrun")
	}
	s.ModelStreams["src/n/x"] = src
	k, e := r.Create(t.Context(), s)
	must(t, e)
	must(t, r.Close())
	r = open(t, c)
	rejectBudget(t, r, s)
	dir := filepath.Join(c.Root, k, "models/src/n")
	bad := filepath.Join(dir, "unsafe")
	for _, link := range []bool{true, false} {
		if link {
			must(t, os.Symlink("x", bad))
		} else {
			must(t, unix.Mkfifo(bad, 0600))
		}
		if e = r.Start(t.Context(), k); e == nil {
			t.Fatal("unsafe tree")
		}
		must(t, r.Close())
		if other, e := rt.New(t.Context(), c); e == nil {
			other.Close()
			t.Fatal("recount followed unsafe entry")
		}
		must(t, os.Remove(bad))
		r = open(t, c)
	}
	must(t, r.Remove(t.Context(), k))
	rejectBudget(t, r, s)
	must(t, r.Cleanup(k))
	k, e = r.Create(t.Context(), s)
	must(t, e)
	finish(t, r, k)
}
