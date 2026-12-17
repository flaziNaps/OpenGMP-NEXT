package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/delivery"
	"golang.org/x/sys/unix"
)

// Source 描述可取消的只读流，Open 应在上下文取消时中断阻塞读取。
type Source struct {
	Size   int64
	SHA256 string
	Open   func(context.Context) (io.ReadCloser, error)
}

// VerifyTo 最多写入声明长度，额外探测一个字节以识别超长流。
func (s Source) VerifyTo(ctx context.Context, w io.Writer) error {
	if s.Size < 0 || s.Open == nil {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f, e := s.Open(ctx)
	if e != nil {
		return e
	}
	h := sha256.New()
	n, e := io.CopyBuffer(io.MultiWriter(w, h), io.LimitReader(f, s.Size), make([]byte, 64<<10))
	if e == nil && n == s.Size {
		var b [1]byte
		if _, err := io.ReadFull(f, b[:]); err != io.EOF {
			e = ErrInvalid
		}
	}
	if n != s.Size || hex.EncodeToString(h.Sum(nil)) != s.SHA256 {
		e = errors.Join(e, ErrInvalid)
	}
	return errors.Join(e, f.Close(), ctx.Err())
}

func stageSources(ctx context.Context, root string, sources map[string]Source, left *usage) error {
	for name, source := range sources {
		parts := strings.Split(name, "/")
		dir := root
		for _, part := range parts[:len(parts)-1] {
			dir = filepath.Join(dir, part)
			if e := os.Mkdir(dir, 0755); e == nil {
				if err := os.Chmod(dir, 0755); err != nil {
					return err
				}
				left.files--
				left.bytes -= 4096
			} else if st, err := os.Lstat(dir); !errors.Is(e, os.ErrExist) || err != nil || !st.IsDir() {
				return ErrUnsafe
			}
		}
		if left.files <= 0 || source.Size > left.bytes {
			return ErrBudget
		}
		left.files--
		left.bytes -= source.Size
		f, e := os.OpenFile(filepath.Join(root, name), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		e = source.VerifyTo(ctx, f)
		if e == nil {
			e = f.Chmod(0444)
		}
		if e = errors.Join(e, f.Close()); e != nil {
			return e
		}
	}
	return nil
}

// walkGroup 同一套遍历用于挂载核验与重启计量，不跟随任何链接或跨越挂载点。
func (d *docker) walkGroup(key, base string, visit func(string, unix.Stat_t) error) error {
	root := d.path(key, base)
	var paths delivery.Paths
	dirs := 0
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		p := filepath.Join(base, rel)
		fd, err := unix.Openat2(int(d.root.Fd()), key+"/"+p, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
		if err != nil {
			return err
		}
		var st unix.Stat_t
		err = unix.Fstat(fd, &st)
		unix.Close(fd)
		if err != nil || int(st.Uid) != os.Getuid() {
			return ErrUnsafe
		}
		if st.Mode&unix.S_IFMT == unix.S_IFDIR {
			if rel != "." {
				dirs++
				var dp delivery.Paths
				if _, ok := dp.Add(rel + "/_"); !ok || dirs > 4096 || base == "outputs" {
					return ErrUnsafe
				}
			}
		} else if rel == "." || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
			return ErrUnsafe
		} else if base == "outputs" && !filename.MatchString(rel) {
			return ErrUnsafe
		} else if _, ok := paths.Add(rel); !ok {
			return ErrUnsafe
		}
		return visit(p, st)
	})
}
