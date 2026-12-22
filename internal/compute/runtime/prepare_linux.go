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

// staging 串行化准备，根锁跨进程独占。发布与交接之间仍由 Runtime 收尾。
const (
	prepareSlot = ".prepare"
	prepareAttr = "user.opengmp.prepare"
	defaultACL  = "system.posix_acl_default"
)

type preparation struct {
	Owner, Engine, Key string
	Bytes, Files       int64
	Target             directoryIdentity
	PreviousACL        []byte
	Birth              *birthHandle `json:",omitempty"`
	Provisional        bool         `json:",omitempty"`
	Unclaimed          bool         `json:",omitempty"`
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

func (p preparation) save(f *os.File, flags int) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if len(data)+len(sum) > 4096 {
		return ErrUnsafe
	}
	if err = unix.Fsetxattr(int(f.Fd()), prepareAttr, append(data, sum[:]...), flags); err != nil {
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

// 只用于识别旧版遗留的临时默认 ACL，以便恢复原值。继承的 ACL 不能证明目录归属。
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

func (d *docker) openDirectory(name string) (*os.File, error) {
	fd, err := unix.Openat2(int(d.root.Fd()), name, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func (p preparation) matches(other *preparation) bool {
	return other != nil && p.Owner == other.Owner && p.Engine == other.Engine && p.Key == other.Key && p.Bytes == other.Bytes && p.Files == other.Files
}

func (d *docker) clearPreparation() error {
	if err := unix.Fremovexattr(int(d.root.Fd()), prepareAttr); err != nil {
		return err
	}
	return d.root.Sync()
}

// 根记录声明意图，子进程在自己创建的目录上单独绑定。主进程补齐创建时间后
// 才撤销根记录并发布。新流程不修改默认 ACL。
func (d *docker) publishPreparation(key string, u usage, limits []byte) error {
	p := preparation{Owner: d.owner, Engine: d.engine, Key: key, Bytes: u.bytes, Files: u.files, Unclaimed: true}
	if err := p.save(d.root, unix.XATTR_CREATE); err != nil {
		return err
	}
	if err := d.createSlot(key); err != nil {
		return err
	}
	root := int(d.root.Fd())
	dir, err := d.openDirectory(prepareSlot)
	if err != nil {
		return err
	}
	defer dir.Close()
	fd := int(dir.Fd())
	p.Target, err = directoryStat(fd, "", unix.AT_EMPTY_PATH)
	if err != nil {
		return err
	}
	birth, err := d.preparation(dir)
	if err != nil || !p.matches(birth) || !birth.Provisional || !birth.Unclaimed || birth.Target != (directoryIdentity{Inode: p.Target.Inode}) {
		return errors.Join(ErrUnsafe, err)
	}
	if birth.Birth == nil {
		return ErrUnsafe
	}
	if err = birth.Birth.verify(fd); err != nil {
		return err
	}
	if err = p.save(dir, unix.XATTR_REPLACE); err != nil {
		return err
	}
	if err = d.clearPreparation(); err != nil {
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
	r := d.budget.lookup(key)
	r.target = p.Target
	r.unclaimed = true
	d.unfinished = key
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
		if !p.Unclaimed {
			if err = d.restoreACL(p); err != nil {
				return err
			}
		}
	}
	dir, err := d.openDirectory(prepareSlot)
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
	if intent != nil && intent.Birth != nil {
		if !intent.Unclaimed || intent.Provisional {
			return ErrUnsafe
		}
		if err = intent.Birth.verify(fd); err != nil {
			return err
		}
		if bound == nil {
			// 首次打开失败时只允许 rmdir，绝不清理目录内容。
			return d.removeSlot(id)
		}
		if !bound.Provisional {
			return ErrUnsafe
		}
	}
	if bound == nil || intent != nil && (!bound.matches(intent) || bound.Unclaimed != intent.Unclaimed) || d.pending != "" && d.pending != bound.Key {
		return ErrUnsafe
	}
	if bound.Provisional {
		if bound.Birth != nil {
			if err = bound.Birth.verify(fd); err != nil {
				return err
			}
		}
		if intent == nil || !bound.Unclaimed || bound.Target != (directoryIdentity{Inode: id.Inode}) {
			return ErrUnsafe
		}
	} else if bound.Target != id {
		return ErrUnsafe
	}
	// 只有完成身份绑定后才允许存在两份常规凭据。写入中断时内容可能不完整。
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		if bound.Provisional || name != "limits" && name != "preparing" {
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
	return d.removeSlot(id)
}

func (d *docker) removeSlot(id directoryIdentity) error {
	if got, e := d.directoryID(prepareSlot); e != nil || got != id {
		return errors.Join(ErrUnsafe, e)
	}
	return unix.Unlinkat(int(d.root.Fd()), prepareSlot, unix.AT_REMOVEDIR)
}

// 交接前撤销自动回收授权并同步。此后到 Go 返回之间若进程退出，
// 调用者可在重连后用 PreparedKeys 查找，不能根据缺少容器推断未交付。
func (d *docker) handoff(key string) error {
	dir, err := d.openDirectory(key)
	if err != nil {
		return err
	}
	defer dir.Close()
	r := d.budget.lookup(key)
	if err = d.checkUnclaimed(dir, key, r); err != nil {
		return err
	}
	p := preparation{Owner: d.owner, Engine: d.engine, Key: key, Bytes: r.bytes, Files: r.files, Target: r.target}
	if err = p.save(dir, unix.XATTR_REPLACE); err != nil {
		// 补偿失败时，只有当前进程能确定没有交付。关闭前必须结算这项责任。
		p.Unclaimed = true
		restoreErr := p.save(dir, unix.XATTR_REPLACE)
		r.handoffUncertain = restoreErr != nil
		return errors.Join(err, restoreErr)
	}
	r.unclaimed = false
	d.unfinished = ""
	return nil
}

func (d *docker) checkUnclaimed(dir *os.File, key string, r *reservation) error {
	p, err := d.preparation(dir)
	if err != nil || p == nil || p.Provisional || !p.Unclaimed || p.Key != key || p.Bytes != r.bytes || p.Files != r.files || p.Target != r.target || !d.preparing(key) {
		return errors.Join(ErrUnsafe, err)
	}
	id, err := directoryStat(int(dir.Fd()), "", unix.AT_EMPTY_PATH)
	if err != nil || id != p.Target {
		return errors.Join(ErrUnsafe, err)
	}
	a, err := d.admission(key)
	if err != nil || a.Key != key || a.Owner != p.Owner || a.Engine != p.Engine || a.StageBytes != p.Bytes || a.StageFiles != p.Files {
		return errors.Join(ErrUnsafe, err)
	}
	return nil
}

// 清理已经开始时由独立记录接管，原目录可能仅剩部分内容或已不存在。
func (d *docker) restoreResponsibility(key string, r *reservation) error {
	if r.intent != nil {
		if !r.intent.Unclaimed {
			return nil
		}
		if r.intent.RemovedID != "" {
			return ErrUnsafe
		}
	} else {
		dir, err := d.openDirectory(key)
		if err != nil {
			return err
		}
		defer dir.Close()
		p, err := d.preparation(dir)
		if err != nil {
			return err
		}
		if p == nil || !p.Unclaimed {
			return nil
		}
		if err = d.checkUnclaimed(dir, key, r); err != nil {
			return err
		}
	}
	if d.unfinished != "" {
		return ErrUnsafe
	}
	r.unclaimed = true
	d.unfinished = key
	return nil
}

func (d *docker) PreparedKeys() ([]string, error) {
	if err := d.enter(); err != nil {
		return nil, err
	}
	defer d.life.RUnlock()
	d.budget.mu.Lock()
	keys := make([]string, 0, len(d.budget.charged))
	for k := range d.budget.charged {
		keys = append(keys, k)
	}
	d.budget.mu.Unlock()
	out := keys[:0]
	for _, k := range keys {
		unlock, err := d.lockKey(k)
		if err != nil {
			return nil, err
		}
		r := d.budget.lookup(k)
		if r != nil && !r.unclaimed && !r.cleaning && r.intent == nil && d.preparing(k) {
			if got, e := d.directoryID(k); e != nil || got != r.target {
				unlock()
				return nil, errors.Join(ErrUnsafe, e)
			}
			out = append(out, k)
		}
		unlock()
	}
	return out, nil
}
