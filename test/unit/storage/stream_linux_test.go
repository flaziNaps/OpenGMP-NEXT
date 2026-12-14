package storage_test

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/storage"
)

type pattern struct {
	offset   int64
	maxBlock int
}

func (p *pattern) Read(buf []byte) (int, error) {
	p.maxBlock = max(p.maxBlock, len(buf))
	for i := range buf {
		buf[i] = byte(p.offset + int64(i))
	}
	p.offset += int64(len(buf))
	return len(buf), nil
}

func roundTrip(t testing.TB, s storage.Storage, n int64) {
	t.Helper()
	ctx := t.Context()
	k := key()
	input := new(pattern)
	expected := sha256.New()
	r, err := s.Put(ctx, k, io.TeeReader(io.LimitReader(input, n), expected))
	must(t, err)
	if input.maxBlock > 64<<10 || r.Size != n || r.SHA256 != fmt.Sprintf("%x", expected.Sum(nil)) {
		t.Fatalf("block=%d result=%+v", input.maxBlock, r)
	}
	f, err := s.Open(ctx, k)
	must(t, err)
	actual := sha256.New()
	size, err := io.Copy(actual, f)
	must(t, errors.Join(err, f.Close()))
	if size != n || fmt.Sprintf("%x", actual.Sum(nil)) != r.SHA256 {
		t.Fatalf("read %d bytes, hash %x", size, actual.Sum(nil))
	}
	must(t, s.Delete(ctx, k))
}

// TestStreaming 验证非整块输入的摘要、读回内容和请求缓冲区上限。
func TestStreaming(t *testing.T) {
	roundTrip(t, local(t, root(t)), 16<<20+13)
}

// BenchmarkStreaming 统计一次生成、写入、校验读回及删除的总分配量。
func BenchmarkStreaming(b *testing.B) {
	for _, mib := range []int64{1, 64, 800} {
		b.Run(fmt.Sprintf("%dMiB", mib), func(b *testing.B) {
			s := local(b, root(b))
			b.ReportAllocs()
			b.SetBytes(mib << 20)
			for b.Loop() {
				roundTrip(b, s, mib<<20)
			}
		})
	}
}
