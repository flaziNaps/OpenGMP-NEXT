package runtime

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// staging 串行化准备，根锁跨进程独占。只有这个槽位允许自动回收，
// 发布后的句柄即便还没有创建容器，也只能由调用方显式清理。
const (
	prepareSlot = ".prepare"
	prepareAttr = "user.opengmp.prepare"
	defaultACL  = "system.posix_acl_default"
	accessACL   = "system.posix_acl_access"
)

type preparation struct {
	Owner, Engine, Key string
	Bytes, Files       int64
	Target             directoryIdentity
	PreviousACL        []byte
}

func attribute(f *os.File, name string) ([]byte, error) {
	var buf [4096]byte
	n, err := unix.Fgetxattr(int(f.Fd()), name, buf[:])
	if errors.Is(err, unix.ENODATA) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

func (p preparation) save(f *os.File) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if len(data)+len(sum) > 4096 {
		return ErrUnsafe
	}
	if err = unix.Fsetxattr(int(f.Fd()), prepareAttr, append(data, sum[:]...), unix.XATTR_CREATE); err != nil {
		return err
	}
	return f.Sync()
}

func (d *docker) preparation(f *os.File) (*preparation, error) {
	data, err := attribute(f, prepareAttr)
	if err != nil || data == nil {
		return nil, err
	}
	if len(data) <= sha256.Size {
		return nil, ErrUnsafe
	}
	body := data[:len(data)-sha256.Size]
	sum := sha256.Sum256(body)
	var p preparation
	if !bytes.Equal(sum[:], data[len(body):]) || json.Unmarshal(body, &p) != nil || p.Owner != d.owner || p.Engine != d.engine || !validKey.MatchString(p.Key) || p.Bytes < 0 || p.Files < 0 {
		return nil, ErrUnsafe
	}
	return &p, nil
}

// ext4 在 mkdir 的同一事务中继承默认 ACL。将本次随机标识编码为
// 五个有序的零权限用户项，掩码也为零，只有属主有权限。这样即使
// mkdir 返回后立即退出，也无需凭目录名或空目录推断归属。
func (p preparation) birthACL() []byte {
	sum := sha256.Sum256([]byte(p.Owner + "\x00" + p.Engine + "\x00" + p.Key))
	// Linux POSIX ACL xattr v2，头和各项均为小端。
	b := binary.LittleEndian.AppendUint32(nil, 2)
	entry := func(tag, perm uint16, id uint32) {
		b = binary.LittleEndian.AppendUint16(b, tag)
		b = binary.LittleEndian.AppendUint16(b, perm)
		b = binary.LittleEndian.AppendUint32(b, id)
	}
	const undefined = ^uint32(0)
	entry(1, 7, undefined)
	for i := range uint32(5) {
		entry(2, 0, (i+1)<<28|binary.LittleEndian.Uint32(sum[4*i:])>>4)
	}
	entry(4, 0, undefined)
	entry(16, 0, undefined)
	entry(32, 0, undefined)
	return b
}

func setDefaultACL(f *os.File, acl []byte) error {
	if acl == nil {
		return unix.Fremovexattr(int(f.Fd()), defaultACL)
	}
	return unix.Fsetxattr(int(f.Fd()), defaultACL, acl, 0)
}

func (d *docker) restoreACL(p *preparation) error {
	acl, err := attribute(d.root, defaultACL)
	if err != nil || bytes.Equal(acl, p.PreviousACL) {
		return err
	}
	if !bytes.Equal(acl, p.birthACL()) {
		return ErrUnsafe
	}
	return setDefaultACL(d.root, p.PreviousACL)
}

func (d *docker) openSlot() (*os.File, error) {
	fd, err := unix.Openat2(int(d.root.Fd()), prepareSlot, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), prepareSlot), nil
}

func (p preparation) verifyBirth(dir *os.File) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &st); err != nil || st.Mode&07777 != 01700 {
		return errors.Join(ErrUnsafe, err)
	}
	for _, name := range []string{defaultACL, accessACL} {
		acl, err := attribute(dir, name)
		if err != nil || !bytes.Equal(acl, p.birthACL()) {
			return errors.Join(ErrUnsafe, err)
		}
	}
	return nil
}

func (d *docker) clearPreparation() error {
	if err := unix.Fremovexattr(int(d.root.Fd()), prepareAttr); err != nil {
		return err
	}
	return d.root.Sync()
}

// 先在根上保存恢复所需的原 ACL 和整批额度。目录身份落盘后才允许
// 撤销根记录、写入常规凭据。无覆盖重命名是唯一的发布点。
func (d *docker) publishPreparation(key string, u usage, limits []byte) error {
	acl, err := attribute(d.root, defaultACL)
	if err != nil {
		return err
	}
	p := preparation{Owner: d.owner, Engine: d.engine, Key: key, Bytes: u.bytes, Files: u.files, PreviousACL: acl}
	if err = p.save(d.root); err != nil {
		return err
	}
	// 仅在 mkdir 期间设置默认 ACL，不改变根访问权限。额外的粘滞位
	// 将槽位与中断时恰好继承默认 ACL 的普通目录区分开。
	if err = setDefaultACL(d.root, p.birthACL()); err != nil {
		return err
	}
	root := int(d.root.Fd())
	err = unix.Mkdirat(root, prepareSlot, 01700)
	if err = errors.Join(err, d.restoreACL(&p)); err != nil {
		return err
	}
	dir, err := d.openSlot()
	if err != nil {
		return err
	}
	defer dir.Close()
	fd := int(dir.Fd())
	p.Target, err = directoryStat(fd, "", unix.AT_EMPTY_PATH)
	if err != nil {
		return err
	}
	if err = p.verifyBirth(dir); err != nil {
		return err
	}
	// 原默认 ACL 只用来恢复根，不随已发布的句柄保存。
	p.PreviousACL = nil
	if err = p.save(dir); err != nil {
		return err
	}
	if err = d.clearPreparation(); err != nil {
		return err
	}
	if err = setDefaultACL(dir, acl); err != nil {
		return err
	}
	if err = unix.Fremovexattr(fd, accessACL); err != nil {
		return err
	}
	if err = unix.Fchmod(fd, 0700); err != nil {
		return err
	}
	if err = writeCredential(fd, "preparing", []byte(d.owner)); err != nil {
		return err
	}
	if err = writeCredential(fd, "limits", limits); err != nil {
		return err
	}
	if err = dir.Sync(); err != nil {
		return err
	}
	if got, e := d.directoryID(prepareSlot); e != nil || got != p.Target {
		return errors.Join(ErrUnsafe, e)
	}
	if err = unix.Renameat2(root, prepareSlot, root, key, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	d.budget.lookup(key).target = p.Target
	return nil
}

func writeCredential(fd int, name string, data []byte) error {
	n, err := unix.Openat(fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(n), name)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// recoverPreparation 在 New 重算前或下一次准入前收尾。恢复失败时
// 整个槽位仍不可用，不能把尚未交接的预留按空目录重算为零。
func (d *docker) recoverPreparation() error {
	p, err := d.preparation(d.root)
	if err != nil {
		return err
	}
	if p != nil {
		if p.Target != (directoryIdentity{}) || d.pending != "" && d.pending != p.Key {
			return ErrUnsafe
		}
		if err = d.restoreACL(p); err != nil {
			return err
		}
	}
	dir, err := d.openSlot()
	if err == nil {
		defer dir.Close()
		if err = d.rollbackSlot(dir, p); err != nil {
			return err
		}
	} else if !errors.Is(err, unix.ENOENT) {
		return err
	}
	if p == nil && dir == nil && d.pending == "" {
		return nil
	}
	if err = d.root.Sync(); err != nil {
		return err
	}
	if p != nil {
		if err = d.clearPreparation(); err != nil {
			return err
		}
	}
	if d.pending != "" {
		d.budget.mu.Lock()
		d.budget.release(d.pending)
		d.budget.mu.Unlock()
		d.pending = ""
	}
	return nil
}

func (d *docker) rollbackSlot(dir *os.File, intent *preparation) error {
	fd := int(dir.Fd())
	id, err := directoryStat(fd, "", unix.AT_EMPTY_PATH)
	if err != nil {
		return err
	}
	bound, err := d.preparation(dir)
	if err != nil {
		return err
	}
	if bound == nil {
		if intent == nil {
			return ErrUnsafe
		}
		if err = intent.verifyBirth(dir); err != nil {
			return err
		}
	} else if bound.Target != id || intent != nil && intent.Key != bound.Key || d.pending != "" && d.pending != bound.Key {
		return ErrUnsafe
	}
	// 不递归清理。未绑定时不允许有任何目录项；绑定后只可能写过
	// 这两个普通文件，写入中断时内容可以不完整。
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		if bound == nil || name != "limits" && name != "preparing" {
			return ErrUnsafe
		}
		var st unix.Stat_t
		if err = unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || int(st.Uid) != os.Getuid() || st.Nlink != 1 {
			return errors.Join(ErrUnsafe, err)
		}
	}
	for _, name := range names {
		if err = unix.Unlinkat(fd, name, 0); err != nil {
			return err
		}
	}
	if got, e := d.directoryID(prepareSlot); e != nil || got != id {
		return errors.Join(ErrUnsafe, e)
	}
	return unix.Unlinkat(int(d.root.Fd()), prepareSlot, unix.AT_REMOVEDIR)
}
