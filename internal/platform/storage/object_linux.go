package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"uuid"

	"golang.org/x/sys/unix"
)

const uploadAttr = "user.opengmp.upload.v1"

// ErrUnverified 表示对象缺少匹配的上传凭据，不能执行回滚删除。
var ErrUnverified = errors.New("upload ownership unverified")

// UploadSource 将一次性上传编号与输入流绑定。仅该流的临时 inode 可获得发布凭据。
// 包装 Storage 的调用方应原样传递该值，普通 Put 不生成上传凭据。
type UploadSource struct {
	io.Reader
	ID string
}

// Put 分块写入并计算摘要。发布前失败返回空结果，发布后始终返回完整结果。
// ErrUncertain 要求核对持久性，仅有 ErrCleanup 时正式对象已确认持久化。
func (s *Local) Put(ctx context.Context, key string, src io.Reader) (result Result, err error) {
	s.life.RLock()
	defer s.life.RUnlock()
	if err = s.check(ctx, key); err != nil {
		return Result{}, err
	}
	name := "put-" + uuid.NewV4().String()
	fd, err := openChild(s.tmp, name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY, 0600)
	if err != nil {
		return Result{}, err
	}
	defer func() {
		if result.Key == "" {
			err = errors.Join(err, s.removeTemp(name))
		}
	}()
	pending, err := stage(ctx, os.NewFile(uintptr(fd), name), key, src)
	if err != nil {
		return Result{}, err
	}

	s.commit.Lock()
	defer s.commit.Unlock()
	// 最后一次取消检查与发布之间存在极短的竞争窗口。进入系统调用后以实际结果为准。
	if err = ctx.Err(); err != nil {
		return Result{}, err
	}
	if err = unix.Renameat2(s.tmp, name, s.objects, key, unix.RENAME_NOREPLACE); err != nil {
		if err == unix.EEXIST {
			return Result{}, fmt.Errorf("%w: %w", ErrExists, err)
		}
		return Result{}, err
	}
	result = pending
	result.Key = key
	// 先确认目标目录，再确认临时名称的移除。任一步失败都不能回滚已发布对象。
	err = s.syncObjects(key)
	if e := unix.Fsync(s.tmp); e != nil {
		err = errors.Join(err, fmt.Errorf("%s: %w: %w", key, ErrCleanup, e))
	}
	return result, err
}

// 独立收尾保证文件关闭失败时不会进入发布阶段。
func stage(ctx context.Context, f *os.File, key string, src io.Reader) (result Result, err error) {
	defer func() { err = errors.Join(err, f.Close()) }()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), checkedReader{ctx, src})
	if err != nil {
		return Result{}, err
	}
	if err = ctx.Err(); err != nil {
		return Result{}, err
	}
	// 凭据和数据在同一 inode 上同步后才允许无覆盖发布，冲突时不会触碰目标。
	if upload, ok := src.(UploadSource); ok {
		if !validKey(upload.ID) {
			return Result{}, ErrInvalidKey
		}
		if err = unix.Fsetxattr(int(f.Fd()), uploadAttr, []byte(upload.ID+":"+key), unix.XATTR_CREATE); err != nil {
			return Result{}, err
		}
	}
	if err = f.Sync(); err != nil {
		return Result{}, err
	}
	return Result{Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

type checkedReader struct {
	ctx context.Context
	src io.Reader
}

func (r checkedReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.src.Read(p)
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	return n, err
}

// 先用 O_PATH 固定 inode，检查类型前不真正打开设备或管道。
func pin(dir int, key string) (int, Info, error) {
	fd, err := openChild(dir, key, unix.O_PATH, 0)
	if err == unix.ENOENT {
		return -1, Info{}, ErrNotFound
	}
	if err != nil {
		return -1, Info{}, err
	}
	var st unix.Stat_t
	err = unix.Fstat(fd, &st)
	// 与删除竞争时，已固定的普通文件可能只剩描述符引用，链接数为零。
	if err == nil && (st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink > 1 ||
		st.Uid != uint32(os.Geteuid()) || st.Mode&077 != 0) {
		err = ErrUnsafe
	}
	if err != nil {
		return -1, Info{}, errors.Join(err, unix.Close(fd))
	}
	return fd, Info{Size: st.Size}, nil
}

// Open 返回由调用方关闭的独立读流。与删除竞争时，已固定的对象仍然可读。
func (s *Local) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	if err := s.check(ctx, key); err != nil {
		return nil, err
	}
	f, err := openRegular(s.objects, key)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func openRegular(dir int, key string) (*os.File, error) {
	fd, _, err := pin(dir, key)
	if err != nil {
		return nil, err
	}
	// 通过进程自身的描述符重新打开同一 inode，避免再次解析可变的对象名称。
	data, err := unix.Open("/proc/self/fd/"+strconv.Itoa(fd), unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err = errors.Join(err, unix.Close(fd)); err != nil {
		if data >= 0 {
			err = errors.Join(err, unix.Close(data))
		}
		return nil, err
	}
	return os.NewFile(uintptr(data), key), nil
}

// Stat 返回正式对象大小。不存在时返回 ErrNotFound，不重新计算摘要。
func (s *Local) Stat(ctx context.Context, key string) (Info, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	if err := s.check(ctx, key); err != nil {
		return Info{}, err
	}
	return s.stat(key)
}

func (s *Local) stat(key string) (Info, error) {
	fd, info, err := pin(s.objects, key)
	if err != nil {
		return Info{}, err
	}
	return info, unix.Close(fd)
}

// Delete 只移除指定的正式对象。即使对象已不存在也同步目录，允许重试确认删除。
func (s *Local) Delete(ctx context.Context, key string) error {
	return s.remove(ctx, key, "", 0)
}

// RollbackUpload 仅删除携带相同上传编号和对象键且未超预留的对象。
// 已不存在时仍同步目录。归属或大小不符返回 ErrUnverified 并保留原件。
func (s *Local) RollbackUpload(ctx context.Context, key, id string, reserved int64) error {
	if !validKey(id) || reserved < 0 {
		return ErrUnverified
	}
	return s.remove(ctx, key, id, reserved)
}

func (s *Local) remove(ctx context.Context, key, id string, reserved int64) error {
	s.life.RLock()
	defer s.life.RUnlock()
	if err := s.check(ctx, key); err != nil {
		return err
	}
	s.commit.Lock()
	defer s.commit.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := s.stat(key)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return s.syncObjects(key)
		}
		return err
	}
	// 根目录独占，commit 串行化全部发布与删除，核对和 unlink 之间不能换件。
	if id != "" {
		if info.Size > reserved {
			return ErrUnverified
		}
		f, e := openRegular(s.objects, key)
		if e != nil {
			return e
		}
		expected := id + ":" + key
		buf := make([]byte, len(expected))
		n, e := unix.Fgetxattr(int(f.Fd()), uploadAttr, buf)
		if closeErr := f.Close(); closeErr != nil {
			return closeErr
		}
		if errors.Is(e, unix.ENODATA) || errors.Is(e, unix.ERANGE) {
			return ErrUnverified
		}
		if e != nil {
			return e
		}
		if string(buf[:n]) != expected {
			return ErrUnverified
		}
	}
	if err := unix.Unlinkat(s.objects, key, 0); err != nil {
		return err
	}
	return s.syncObjects(key)
}

func (s *Local) syncObjects(key string) error {
	if err := unix.Fsync(s.objects); err != nil {
		return fmt.Errorf("%s: %w: %w", key, ErrUncertain, err)
	}
	return nil
}
