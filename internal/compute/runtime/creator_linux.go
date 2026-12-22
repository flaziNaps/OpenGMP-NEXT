package runtime

import (
	"encoding/binary"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

const creatorName = "opengmp-runtime-mkdir"

// 子进程仅继承已加锁的根描述符，不依赖父进程继续运行。即使父进程在
// mkdir 后退出，重连也必须等子进程写完目录凭据并释放锁。
func (d *docker) createSlot(key string) error {
	child, err := os.StartProcess("/proc/self/exe", []string{creatorName, d.owner, d.engine, key}, &os.ProcAttr{
		Files: []*os.File{nil, nil, nil, d.root}, Env: []string{},
	})
	if err != nil {
		return err
	}
	state, err := child.Wait()
	if err != nil {
		return err
	}
	if state.Success() {
		return nil
	}
	if n := state.ExitCode(); n > 0 && n < 126 {
		return unix.Errno(n)
	}
	return ErrUnsafe
}

// 仅同一可执行文件的内部入口使用描述符 3。独立进程不启动服务或连接引擎。
func init() {
	if len(os.Args) != 4 || os.Args[0] != creatorName {
		return
	}
	root := os.NewFile(3, "root")
	if root == nil {
		unix.Exit(126)
	}
	d := docker{root: root, owner: os.Args[1], engine: os.Args[2]}
	if err := d.bindSlot(os.Args[3]); err != nil {
		var code unix.Errno
		if errors.As(err, &code) && code > 0 && code < 126 {
			unix.Exit(int(code))
		}
		unix.Exit(126)
	}
	unix.Exit(0)
}

func (d *docker) bindSlot(key string) error {
	root := int(d.root.Fd())
	if err := unix.Flock(root, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	p, err := d.preparation(d.root)
	if err != nil || p == nil || p.Key != key || !p.Unclaimed || p.Provisional || p.Target != (directoryIdentity{}) {
		return errors.Join(ErrUnsafe, err)
	}
	// 默认 ACL 的首项是属主权限。拒绝无法打开或写入的新目录，
	// 不在创建之后按路径修补权限。子进程独立设置 umask。
	acl, err := attribute(d.root, defaultACL)
	if err != nil {
		return err
	}
	if acl != nil && (len(acl) < 12 || binary.LittleEndian.Uint16(acl[6:]) != 7) {
		return unix.EACCES
	}
	unix.Umask(0077)
	watch, err := watchBirth(root)
	if err != nil {
		return err
	}
	defer unix.Close(watch)
	if err = unix.Mkdirat(root, prepareSlot, 0700); err != nil {
		return err
	}
	birth, err := readBirth(watch)
	if err != nil {
		return err
	}
	// 首次打开失败时，把内核给出的创建凭据留在根上。恢复时仍须
	// 核对文件句柄，不能根据同名、空目录或继承属性推断归属。
	remember := func(cause error) error {
		p.Birth = birth
		return errors.Join(cause, p.save(d.root, unix.XATTR_REPLACE))
	}
	dir, err := d.openDirectory(prepareSlot)
	if err != nil {
		return remember(err)
	}
	defer dir.Close()
	fd := int(dir.Fd())
	if err = birth.verify(fd); err != nil {
		if errors.Is(err, ErrUnsafe) {
			return err
		}
		return remember(err)
	}
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return remember(err)
	}
	bound := *p
	bound.Birth = birth
	bound.Target.Inode = st.Ino
	bound.Provisional = true
	if err = bound.save(dir, unix.XATTR_CREATE); err != nil {
		var current unix.Stat_t
		if unix.Fstatat(root, prepareSlot, &current, unix.AT_SYMLINK_NOFOLLOW) == nil && current.Ino == st.Ino && current.Dev == st.Dev {
			if e := unix.Unlinkat(root, prepareSlot, unix.AT_REMOVEDIR); e == nil {
				return err
			} else {
				err = errors.Join(err, e)
			}
		}
		return remember(err)
	}
	return nil
}
