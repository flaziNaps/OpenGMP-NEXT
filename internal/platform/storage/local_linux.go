package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"uuid"

	"golang.org/x/sys/unix"
)

// Local 独占一个 Linux 本地目录。请用 NewLocal 构造，使用后不得复制。
type Local struct {
	life               sync.RWMutex
	active, bound      bool
	root, objects, tmp int
	// 串行化目录变更和确认，避免同一标识在检查与删除之间被重新发布。
	commit sync.Mutex
}

var _ Storage = (*Local)(nil)

const dirFlags = unix.O_DIRECTORY | unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC

// NewLocal 创建或打开规范的绝对路径，拒绝符号链接。
// 根目录与内部目录须归运行账号所有且权限为 0700。
// 运行账号须独占管理目录内容。取得非阻塞独占锁后才恢复临时区。
func NewLocal(path string) (*Local, error) {
	s, err := initialize(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInit, err)
	}
	return s, nil
}

func initialize(path string) (s *Local, err error) {
	if !filepath.IsAbs(path) || path == "/" || filepath.Clean(path) != path {
		return nil, ErrUnsafe
	}
	root, err := openRoot(path)
	if err != nil {
		return nil, err
	}
	local := &Local{active: true, root: root, objects: -1, tmp: -1}
	defer func() {
		if err != nil {
			err = errors.Join(err, local.Close())
		}
	}()
	// 锁绑定目录本身，删除或重建普通锁文件无法绕过独占权。
	if err = unix.Flock(root, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: %w", ErrBusy, err)
		}
		return nil, err
	}
	if err = checkDir(root); err != nil {
		return nil, err
	}
	if local.objects, err = privateDir(root, "objects"); err != nil {
		return nil, err
	}
	if local.tmp, err = privateDir(root, "tmp"); err != nil {
		return nil, err
	}
	if err = unix.Fsync(root); err != nil {
		return nil, err
	}
	if err = unix.Fsync(local.objects); err != nil {
		return nil, err
	}
	if err = unix.Faccessat(local.objects, ".", unix.W_OK|unix.X_OK, unix.AT_EACCESS); err != nil {
		return nil, err
	}
	// 先释放残留文件占用的空间，避免磁盘已满时无法创建探测文件。
	if err = local.recoverTemp(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCleanup, err)
	}
	if err = local.probe(); err != nil {
		return nil, err
	}
	if err = unix.Fsync(local.tmp); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCleanup, err)
	}
	return local, nil
}

// 逐级固定目录描述符。即使上次创建后同步失败，本次也会补齐父目录同步。
func openRoot(path string) (int, error) {
	fd, err := unix.Open("/", dirFlags, 0)
	if err != nil {
		return -1, err
	}
	for part := range strings.SplitSeq(path[1:], "/") {
		next, e := unix.Openat(fd, part, dirFlags, 0)
		if e == unix.ENOENT {
			if e = unix.Mkdirat(fd, part, 0700); e == nil || e == unix.EEXIST {
				next, e = unix.Openat(fd, part, dirFlags, 0)
			}
		}
		if e == nil {
			e = unix.Fsync(fd)
		}
		if err = errors.Join(e, unix.Close(fd)); err != nil {
			if next >= 0 {
				err = errors.Join(err, unix.Close(next))
			}
			return -1, err
		}
		fd = next
	}
	return fd, nil
}

// 所有内部名称都是单个路径分量。禁止跨挂载点，确保发布不跨文件系统。
func openChild(parent int, name string, flags, mode uint64) (int, error) {
	return unix.Openat2(parent, name, &unix.OpenHow{
		Flags: flags | unix.O_CLOEXEC | unix.O_NOFOLLOW, Mode: mode,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
}

func privateDir(root int, name string) (int, error) {
	if err := unix.Mkdirat(root, name, 0700); err != nil && err != unix.EEXIST {
		return -1, err
	}
	fd, err := openChild(root, name, dirFlags, 0)
	if err != nil {
		return -1, err
	}
	if err = checkDir(fd); err != nil {
		return -1, errors.Join(err, unix.Close(fd))
	}
	return fd, nil
}

func checkDir(fd int) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Uid != uint32(os.Geteuid()) || st.Mode&0777 != 0700 {
		return ErrUnsafe
	}
	return nil
}

// 在临时区验证上传凭据、文件同步、描述符重开和禁止覆盖的重命名，探测不会创建正式对象。
func (s *Local) probe() (err error) {
	name := "put-" + uuid.NewV4().String()
	fd, err := openChild(s.tmp, name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.removeTemp(name)) }()
	if err = unix.Fsetxattr(fd, uploadAttr, []byte(name), unix.XATTR_CREATE); err != nil {
		return errors.Join(err, unix.Close(fd))
	}
	expected := name
	if err = errors.Join(unix.Fsync(fd), unix.Close(fd)); err != nil {
		return err
	}
	next := "put-" + uuid.NewV4().String()
	if err = unix.Renameat2(s.tmp, name, s.tmp, next, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	name = next
	f, err := openRegular(s.tmp, name)
	if err != nil {
		return err
	}
	buf := make([]byte, len(expected))
	n, err := unix.Fgetxattr(int(f.Fd()), uploadAttr, buf)
	if err == nil && string(buf[:n]) != expected {
		err = ErrUnsafe
	}
	return errors.Join(err, f.Close())
}

func (s *Local) removeTemp(name string) error {
	if err := unix.Unlinkat(s.tmp, name, 0); err != nil {
		return fmt.Errorf("%w: %w", ErrCleanup, err)
	}
	// 发布失败后的清理也须持久化，才能允许立即退还预留。
	if err := unix.Fsync(s.tmp); err != nil {
		return errors.Join(ErrCleanup, err)
	}
	return nil
}

func (s *Local) recoverTemp() (err error) {
	fd, err := openChild(s.tmp, ".", dirFlags, 0)
	if err != nil {
		return err
	}
	dir := os.NewFile(uintptr(fd), "tmp")
	defer func() { err = errors.Join(err, dir.Close()) }()
	for {
		names, e := dir.Readdirnames(128)
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		for _, name := range names {
			id, ok := strings.CutPrefix(name, "put-")
			if !ok || !validKey(id) {
				continue
			}
			// unlinkat 只移除目录项，不跟随链接，也不递归进入目录。
			if e = unix.Unlinkat(s.tmp, name, 0); e != nil {
				return e
			}
		}
	}
	return nil
}

// Close 等待在途操作结束，再释放目录和锁。重复关闭安全。
// 后续调用返回 ErrClosed，已交付的独立读流仍由调用方关闭。
func (s *Local) Close() error {
	s.life.Lock()
	defer s.life.Unlock()
	if !s.active {
		return nil
	}
	s.active = false
	var err error
	for _, fd := range []int{s.tmp, s.objects, s.root} {
		if fd >= 0 {
			err = errors.Join(err, unix.Close(fd))
		}
	}
	return err
}

func (s *Local) check(ctx context.Context, key string) error {
	if !s.active {
		return ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validKey(key) {
		return ErrInvalidKey
	}
	return nil
}
