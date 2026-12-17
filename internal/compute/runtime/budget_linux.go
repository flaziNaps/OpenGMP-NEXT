package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sync"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/delivery"
	"golang.org/x/sys/unix"
)

type usage struct{ bytes, files int64 }

type stagingBudget struct {
	mu      sync.Mutex
	used    usage
	charged map[string]usage
}

func (u *usage) add(n int64) error {
	if n < 0 || n > math.MaxInt64-u.bytes || u.files == math.MaxInt64 {
		return ErrBudget
	}
	u.bytes += n
	u.files++
	return nil
}

func (b Staging) measure(s Spec) (usage, error) {
	var u usage
	for _, group := range []struct {
		streams     map[string]Source
		files       map[string][]byte
		count, size int64
	}{
		{s.InputStreams, s.Inputs, b.Inputs, b.InputBytes}, {s.ModelStreams, s.Models, b.Models, b.ModelBytes},
	} {
		if int64(len(group.files)+len(group.streams)) > group.count {
			return u, ErrBudget
		}
		var paths delivery.Paths
		for name, data := range group.files {
			paths.Add(name)
			if !filename.MatchString(name) {
				return u, ErrInvalid
			}
			n := int64(len(data))
			if n > group.size || u.add(n) != nil || u.bytes > b.RunBytes {
				return u, ErrBudget
			}
		}
		for name, src := range group.streams {
			dirs, ok := paths.Add(name)
			if !ok || len(src.SHA256) != 64 || src.Open == nil {
				return u, ErrInvalid
			}
			if src.Size > group.size || u.add(src.Size) != nil {
				return u, ErrBudget
			}
			for range dirs {
				if u.add(4096) != nil {
					return u, ErrBudget
				}
			}
			if u.bytes > b.RunBytes {
				return u, ErrBudget
			}
		}
	}
	return u, nil
}

// 重启时按落盘副本重新计量，包含未确认创建和已删除但未清理的目录。
// 降额允许观察和清理存量，禁止继续超额暂存。
func (d *docker) recount() error {
	b := &d.budget
	b.charged = make(map[string]usage)
	dirs, err := os.ReadDir(d.cfg.Root)
	if err != nil {
		return err
	}
	for _, entry := range dirs {
		key := entry.Name()
		if key == ".access" && entry.IsDir() {
			continue
		}
		if key == ".runtime-"+d.cfg.Instance {
			continue
		}
		if !validKey.MatchString(key) || !entry.IsDir() {
			return ErrUnsafe
		}
		var u usage
		for _, group := range []string{"inputs", "models"} {
			path := d.path(key, group)
			st, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if !st.IsDir() {
				return ErrUnsafe
			}
			err = d.walkGroup(key, group, func(p string, st unix.Stat_t) error {
				if p == group {
					return nil
				}
				if st.Mode&unix.S_IFMT == unix.S_IFDIR {
					return u.add(4096)
				}
				return u.add(st.Size)
			})
			if err != nil {
				return err
			}
		}
		// 部分清理失败时，按原始预留和实际副本中的较大值计量。
		data, e := os.ReadFile(d.path(key, "limits"))
		if e == nil {
			var a admission
			if json.Unmarshal(data, &a) != nil {
				return ErrUnsafe
			}
			u.bytes = max(u.bytes, a.StageBytes)
			u.files = max(u.files, a.StageFiles)
		} else if !errors.Is(e, os.ErrNotExist) {
			return e
		}
		if err = b.charge(key, u, math.MaxInt64, math.MaxInt64); err != nil {
			return err
		}
	}
	return nil
}

func (b *stagingBudget) charge(key string, u usage, maxBytes, maxFiles int64) error {
	if _, ok := b.charged[key]; ok {
		return ErrUnsafe
	}
	if u.bytes > maxBytes-b.used.bytes || u.files > maxFiles-b.used.files {
		return ErrBudget
	}
	b.used.bytes += u.bytes
	b.used.files += u.files
	b.charged[key] = u
	return nil
}

func (b *stagingBudget) release(key string) {
	u := b.charged[key]
	b.used.bytes -= u.bytes
	b.used.files -= u.files
	delete(b.charged, key)
}

// 以块为单位估算小文件取整、目录、元数据与安全余量，不把可用空间当作独占配额。
func (d *docker) space(u usage) error {
	var fs unix.Statfs_t
	if err := unix.Fstatfs(int(d.root.Fd()), &fs); err != nil {
		return err
	}
	return d.cfg.Stage.CheckSpace(u.bytes, u.files, fs.Bsize, fs.Bavail, fs.Ffree)
}

// CheckSpace 按逻辑字节和含目录的条目总数估算剩余块与 inode，保留元数据余量。
// 实际准入仍须在预算锁内使用最新的文件系统统计。
func (b Staging) CheckSpace(size, entries, blockSize int64, available, inodes uint64) error {
	if blockSize <= 0 || size < 0 || entries < 0 || b.FreeBytes <= 0 {
		return ErrUnsafe
	}
	for _, n := range []uint64{uint64(b.FreeBytes-1)/uint64(blockSize) + 1, uint64(size / blockSize), uint64(entries), uint64(entries), 32} {
		if n > available {
			return ErrBudget
		}
		available -= n
	}
	if inodes < uint64(entries)+32 {
		return ErrBudget
	}
	return nil
}

// 将空间检查、额度预留和副本落盘串行化，引擎请求不持有预算锁。
func (d *docker) prepare(ctx context.Context, key string, s Spec, r Resources, u usage) error {
	b := &d.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := d.space(u); err != nil {
		return err
	}
	if err := b.charge(key, u, d.cfg.Stage.TotalBytes, d.cfg.Stage.TotalFiles); err != nil {
		return err
	}
	dir := filepath.Join(d.cfg.Root, key)
	if err := os.Mkdir(dir, 0700); err != nil {
		b.release(key)
		return err
	}
	if err := d.stage(ctx, dir, s, r, u); err != nil {
		return errors.Join(err, d.discardLocked(key))
	}
	return nil
}

func (d *docker) discardLocked(key string) error {
	// 先处理副本，失败时保留身份与清理凭据以便重试。
	for _, group := range []string{"inputs", "models", "outputs"} {
		if err := os.RemoveAll(d.path(key, group)); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(filepath.Join(d.cfg.Root, key)); err != nil {
		return err
	}
	d.budget.release(key)
	return nil
}

func (d *docker) discard(key string) error {
	d.budget.mu.Lock()
	defer d.budget.mu.Unlock()
	return d.discardLocked(key)
}
