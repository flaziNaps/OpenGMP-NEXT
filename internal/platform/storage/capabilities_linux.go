package storage

import (
	"context"
	"errors"
	"io"
	"math"
	"os"

	"golang.org/x/sys/unix"
)

// OpenSeek 通过与 Open 相同的安全检查，返回独立可定位的只读流。调用方负责关闭。
func (s *Local) OpenSeek(ctx context.Context, key string) (io.ReadSeekCloser, error) {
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

// Available 返回临时区所在文件系统对普通用户可用的字节数。
func (s *Local) Available() (int64, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	if !s.active {
		return 0, ErrClosed
	}
	var st unix.Statfs_t
	if err := unix.Fstatfs(s.tmp, &st); err != nil {
		return 0, err
	}
	if st.Frsize <= 0 || st.Bavail > uint64(math.MaxInt64/st.Frsize) {
		return 0, ErrUnsafe
	}
	return int64(st.Bavail) * st.Frsize, nil
}

// Bind 核对部署标识。仅首次启动且正式对象区为空时允许创建标识。
// 必须在取得根目录独占权后、开始业务操作前调用。成功后重复绑定返回 ErrBusy。
func (s *Local) Bind(id string, initialize bool) error {
	s.life.Lock()
	defer s.life.Unlock()
	if !s.active {
		return ErrClosed
	}
	// 单个 Local 实例也只能启动一次上层恢复，防止与在途写入竞争。
	if s.bound {
		return ErrBusy
	}
	if !validKey(id) {
		return ErrInvalidKey
	}
	const marker = ".deployment"
	r, err := openRegular(s.objects, marker)
	if errors.Is(err, ErrNotFound) && initialize {
		fd, e := openChild(s.objects, ".", dirFlags, 0)
		if e != nil {
			return e
		}
		dir := os.NewFile(uintptr(fd), "objects")
		_, e = dir.Readdirnames(1)
		if closeErr := dir.Close(); closeErr != nil {
			return closeErr
		}
		if e != io.EOF {
			return ErrUnsafe
		}
		fd, e = openChild(s.objects, marker, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		f := os.NewFile(uintptr(fd), marker)
		_, e = f.WriteString(id)
		err = errors.Join(e, f.Sync(), f.Close(), unix.Fsync(s.objects))
		s.bound = err == nil
		return err
	}
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(r, 37))
	if err = errors.Join(err, r.Close()); err != nil {
		return err
	}
	if string(data) != id {
		return ErrUnsafe
	}
	err = unix.Fsync(s.objects)
	s.bound = err == nil
	return err
}
