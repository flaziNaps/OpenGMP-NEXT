package runtime_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"strings"
	"testing"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/inputpath"
)

func TestSourceBounds(t *testing.T) {
	for _, x := range []struct {
		name, body, want string
		valid            bool
	}{
		{"short", "ab", "abc", false}, {"long", "abcd", "abc", false}, {"digest", "abd", "abc", false}, {"empty", "", "", true}, {"good", "abc", "abc", true}, {"cancel", "abc", "abc", false}, {"disconnect", "abc", "abc", false},
	} {
		t.Run(x.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			source := rt.Source{Size: int64(len(x.want)), SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(x.want))), Open: func(context.Context) (io.ReadCloser, error) {
				if x.name == "cancel" {
					cancel()
				}
				if x.name == "disconnect" {
					r, w := io.Pipe()
					go func() { io.WriteString(w, x.body); w.CloseWithError(io.ErrUnexpectedEOF) }()
					return r, nil
				}
				return io.NopCloser(strings.NewReader(x.body)), nil
			}}
			var b strings.Builder
			if e := source.VerifyTo(ctx, &b); (e == nil) != x.valid || b.Len() > len(x.want) {
				t.Fatal(e, b.Len())
			}
		})
	}
}

func TestDeliveryPaths(t *testing.T) {
	for _, p := range []string{"", "/bad", "..", "x/../a", "a/.", "x//y", "x\\y", "a\x00b", strings.Repeat("a/", 18) + "b", strings.Repeat("x", 256)} {
		if _, ok := new(inputpath.Paths).Add(p); ok {
			t.Fatal(p)
		}
	}
	var paths inputpath.Paths
	for _, p := range []string{"a/b", "c", "数据/河流.shp", "数据/河流.shx"} {
		if _, ok := paths.Add(p); !ok {
			t.Fatal(p)
		}
	}
	for _, p := range []string{"a", "a/b", "c/d"} {
		if _, ok := paths.Add(p); ok {
			t.Fatal(p)
		}
	}
	for i := range 4095 {
		if _, ok := paths.Add(fmt.Sprintf("d%d/x", i)); ok != (i < 4094) {
			t.Fatal(i)
		}
	}
}

func TestSpaceBoundaries(t *testing.T) {
	b := rt.Defaults().Stage
	b.FreeBytes = 4096
	if e := b.CheckSpace(4096, 3, 4096, 40, 35); e != nil {
		t.Fatal(e)
	}
	if b.CheckSpace(4096, 3, 4096, 39, 35) != rt.ErrBudget || b.CheckSpace(4096, 3, 4096, 40, 34) != rt.ErrBudget {
		t.Fatal("insufficient blocks or inodes")
	}
}
