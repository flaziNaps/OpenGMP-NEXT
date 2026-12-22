package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

const cleanupPrefix = ".cleanup-"

// 根的独占锁和每个句柄的互斥锁保护记录。预算锁只保护索引与总量。
type reservation struct {
	usage
	target             directoryIdentity
	intent             *cleanupRecord
	cleaning, unlinked bool
}

func (b *stagingBudget) lookup(key string) *reservation {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.charged[key]
}

// Owner 含实例随机标识及根设备和 inode。目标另核对创建时间，防止 inode 被复用。
type directoryIdentity struct {
	Inode uint64
	Born  unix.StatxTimestamp
}

type cleanupRecord struct {
	Owner, Engine, Key, RemovedID string
	Target                        directoryIdentity
	Bytes, Files                  int64
}

func (d *docker) directoryID(key string) (directoryIdentity, error) {
	return directoryStat(int(d.root.Fd()), key, unix.AT_SYMLINK_NOFOLLOW)
}

func directoryStat(fd int, name string, flags int) (directoryIdentity, error) {
	var st unix.Statx_t
	err := unix.Statx(fd, name, flags, unix.STATX_BASIC_STATS|unix.STATX_BTIME, &st)
	if err != nil {
		return directoryIdentity{}, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || int(st.Uid) != os.Getuid() || st.Mask&unix.STATX_BTIME == 0 {
		return directoryIdentity{}, ErrUnsafe
	}
	return directoryIdentity{st.Ino, st.Btime}, nil
}

func (d *docker) preparing(key string) bool {
	var st unix.Stat_t
	if unix.Lstat(d.path(key, "preparing"), &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || int(st.Uid) != os.Getuid() || st.Nlink != 1 || st.Size != int64(len(d.owner)) {
		return false
	}
	data, err := d.credential(key, "preparing")
	if err != nil || string(data) != d.owner {
		return false
	}
	for _, name := range []string{"creating", "ready", "observed", "started", "removed", "active"} {
		if _, e := os.Lstat(d.path(key, name)); !os.IsNotExist(e) {
			return false
		}
	}
	return true
}

// 匿名文件写入并同步后才发布，进程提前退出不留下半条记录，也不覆盖已有证据。
func (d *docker) publishRecord(name string, rec any) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	return writeCredential(int(d.root.Fd()), name, append(data, sum[:]...))
}

// 准备凭据同样使用匿名文件，恢复时可直接核验所有可见凭据，不必推断写入进度。
func writeCredential(root int, name string, data []byte) error {
	fd, err := unix.Openat(root, ".", unix.O_TMPFILE|unix.O_WRONLY|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	if st, e := f.Stat(); e != nil || st.Mode().Perm() != 0600 {
		return errors.Join(ErrUnsafe, e)
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return unix.Linkat(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", fd), root, name, unix.AT_SYMLINK_FOLLOW)
}

func (d *docker) readRecord(name string) ([]byte, error) {
	fd, err := unix.Openat2(int(d.root.Fd()), name, &unix.OpenHow{
		Flags: unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
	if err != nil {
		return nil, errors.Join(ErrUnsafe, err)
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0077 != 0 || st.Nlink != 1 || int(st.Uid) != os.Getuid() || st.Size > 4096 || st.Size <= sha256.Size {
		return nil, ErrUnsafe
	}
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || int64(len(data)) != st.Size {
		return nil, errors.Join(ErrUnsafe, err)
	}
	body := data[:len(data)-sha256.Size]
	sum := sha256.Sum256(body)
	if !bytes.Equal(data[len(body):], sum[:]) {
		return nil, ErrUnsafe
	}
	return body, nil
}

func (d *docker) readCleanup(key string) (*cleanupRecord, error) {
	body, err := d.readRecord(cleanupPrefix + key)
	if err != nil {
		return nil, err
	}
	var rec cleanupRecord
	if json.Unmarshal(body, &rec) != nil ||
		rec.Owner != d.owner || rec.Engine != d.engine || rec.Key != key || rec.Target.Inode == 0 ||
		rec.Bytes < 0 || rec.Files < 0 || rec.RemovedID != "" && !validID.MatchString(rec.RemovedID) {
		return nil, ErrUnsafe
	}
	return &rec, nil
}

// discard 仅在未提交创建或引擎明确拒绝时调用。
func (d *docker) discard(key string) error { return d.beginCleanup(key, "") }

func (d *docker) beginCleanup(key, id string) error {
	r := d.budget.lookup(key)
	target, err := d.directoryID(key)
	if err != nil || r == nil || r.target != target {
		return errors.Join(ErrUnsafe, err)
	}
	r.cleaning = true
	rec := &cleanupRecord{Owner: d.owner, Engine: d.engine, Key: key, RemovedID: id, Target: target, Bytes: r.bytes, Files: r.files}
	if err = d.publishRecord(cleanupPrefix+key, rec); err != nil {
		return err
	}
	r.intent = rec
	return d.finishCleanup(key, r)
}

func (d *docker) resumeCleanup(key string, r *reservation) error {
	if !r.unlinked {
		rec, err := d.readCleanup(key)
		if err != nil || *rec != *r.intent {
			return errors.Join(ErrUnsafe, err)
		}
		if rec.RemovedID != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err = d.confirmAbsent(ctx, key, rec.RemovedID); err != nil {
				return err
			}
		}
	}
	return d.finishCleanup(key, r)
}

func (d *docker) finishCleanup(key string, r *reservation) error {
	// 重试也要先同步记录的目录项，避免上次发布后的同步错误被跳过。
	if !r.unlinked {
		if err := d.root.Sync(); err != nil {
			return err
		}
		if err := d.removeTarget(key, r.intent.Target); err != nil {
			return err
		}
		// 先持久化目录消失，再撤掉独立凭据。此时只剩凭据的句柄仍占原预算。
		if err := d.root.Sync(); err != nil {
			return err
		}
		if err := unix.Unlinkat(int(d.root.Fd()), cleanupPrefix+key, 0); err != nil {
			return err
		}
		r.unlinked = true
	}
	// 最后一次同步若失败，进程内保留预留并仅重试同步。重连在扫描前同步根。
	if err := d.root.Sync(); err != nil {
		return err
	}
	d.budget.mu.Lock()
	d.budget.release(key)
	d.budget.mu.Unlock()
	return nil
}

func (d *docker) removeTarget(key string, want directoryIdentity) error {
	root := int(d.root.Fd())
	fd, err := unix.Openat2(root, key, &unix.OpenHow{Flags: unix.O_DIRECTORY | unix.O_RDONLY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return errors.Join(ErrUnsafe, err)
	}
	dir := os.NewFile(uintptr(fd), key)
	defer dir.Close()
	// 固定本次授权的目录，绝不根据持久记录提供的路径递归删除。
	if got, e := directoryStat(fd, "", unix.AT_EMPTY_PATH); e != nil || got != want {
		return ErrUnsafe
	}
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err = os.RemoveAll(fmt.Sprintf("/proc/self/fd/%d/%s", fd, name)); err != nil {
			return err
		}
	}
	if got, e := d.directoryID(key); e != nil || got != want {
		return ErrUnsafe
	}
	return unix.Unlinkat(root, key, unix.AT_REMOVEDIR)
}
