package runtime

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/inputpath"
	"golang.org/x/sys/unix"
)

type usage struct{ bytes, files int64 }

type stagingBudget struct {
	mu      sync.Mutex
	used    usage
	charged map[string]*reservation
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
	if int64(len(s.Inputs)) > b.Files {
		return u, ErrBudget
	}
	var paths inputpath.Paths
	for name, src := range s.Inputs {
		dirs, ok := paths.Add(name)
		if !ok || !validID.MatchString(src.SHA256) || src.Open == nil {
			return u, ErrInvalid
		}
		if src.Size > b.FileBytes || u.add(src.Size) != nil {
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
	return u, nil
}

// 重启时按落盘副本重新计量，包含未确认创建和已删除但未清理的目录。
// 降额允许观察和清理存量，禁止继续超额暂存。
func (d *docker) recount() error {
	b := &d.budget
	b.charged = make(map[string]*reservation)
	// 上次若在移除记录后、同步根之前退出，先确认当前目录状态持久化。
	if err := d.root.Sync(); err != nil {
		return err
	}
	if err := d.recoverPreparation(); err != nil {
		return err
	}
	dirs, err := os.ReadDir(d.cfg.Root)
	if err != nil {
		return err
	}
	// 同一份副本可能仅剩清理记录，也可能两者并存。按句柄聚合后只扣一次。
	keys := make(map[string]bool)
	for _, entry := range dirs {
		name := entry.Name()
		if name == ".runtime-"+d.cfg.Instance {
			continue
		}
		key, record := strings.CutPrefix(name, cleanupPrefix)
		if !validKey.MatchString(key) || record == entry.IsDir() {
			return ErrUnsafe
		}
		keys[key] = keys[key] || record
	}
	for key, pending := range keys {
		var intent *cleanupRecord
		if pending {
			var e error
			intent, e = d.readCleanup(key)
			if e != nil {
				return e
			}
		}
		target, err := d.directoryID(key)
		if err != nil && !(pending && errors.Is(err, unix.ENOENT)) {
			return err
		}
		if pending && err == nil && target != intent.Target {
			return ErrUnsafe
		}
		var u usage
		if _, err := os.Lstat(d.path(key, "models")); !os.IsNotExist(err) {
			return ErrUnsafe
		}
		const group = "inputs"
		st, err := os.Lstat(d.path(key, group))
		if !errors.Is(err, os.ErrNotExist) {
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
		// 部分清理保留原预算；残存内容多于记录说明证据不一致。
		if pending {
			if u.bytes > intent.Bytes || u.files > intent.Files {
				return ErrUnsafe
			}
			u = usage{intent.Bytes, intent.Files}
		} else {
			a, e := d.admission(key)
			if e == nil {
				if a.StageBytes < 0 || a.StageFiles < 0 {
					return ErrUnsafe
				}
				u.bytes = max(u.bytes, a.StageBytes)
				u.files = max(u.files, a.StageFiles)
			} else if errors.Is(e, os.ErrNotExist) {
				if !d.preparing(key) {
					return fmt.Errorf("%w: 句柄 %s 缺少预算和清理凭据", ErrUnsafe, key)
				}
			} else {
				return e
			}
		}
		if err = b.charge(key, u, math.MaxInt64, math.MaxInt64); err != nil {
			return err
		}
		b.charged[key].target = target
		b.charged[key].intent = intent
		if err := d.restoreResponsibility(key, b.charged[key]); err != nil {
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
	b.charged[key] = &reservation{usage: u}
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
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.unfinished != "" {
		if err := d.Cleanup(d.unfinished); err != nil {
			return err
		}
		d.unfinished = ""
	}
	if d.pending != "" {
		if err := d.recoverPreparation(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	// 当前进程没有未决预留时，外来的同名对象不能进入回滚路径。
	if _, err := os.Lstat(d.path("", prepareSlot)); !errors.Is(err, os.ErrNotExist) {
		return errors.Join(ErrUnsafe, err)
	}
	limits, err := d.stageLimits(key, s, r, u)
	if err != nil {
		return err
	}
	if err := d.space(u); err != nil {
		return err
	}
	b.mu.Lock()
	err = b.charge(key, u, d.cfg.Stage.TotalBytes, d.cfg.Stage.TotalFiles)
	b.mu.Unlock()
	if err != nil {
		return err
	}
	dir := filepath.Join(d.cfg.Root, key)
	if err := d.publishPreparation(key, u, limits); err != nil {
		d.pending = key
		return errors.Join(err, d.recoverPreparation())
	}
	if err := d.stage(ctx, dir, s, u); err != nil {
		return errors.Join(err, d.abortPreparation(key))
	}
	return nil
}

// 仅在持有 staging 和本次句柄锁时调用。失败时由下一次准入重试。
func (d *docker) abortPreparation(key string) error {
	if err := d.discard(key); err != nil {
		return err
	}
	d.unfinished = ""
	return nil
}
