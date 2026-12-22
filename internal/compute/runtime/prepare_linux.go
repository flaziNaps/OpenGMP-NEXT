package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

const prepareRecord = ".preparing.json"
const preparePrefix = ".prepare-"

type preparation struct {
	Owner, Engine, Key string
	Bytes, Files       int64
	unlinked           bool // 仅在记录已撤销而根同步失败时，重试最后一次同步。
}

func (d *docker) openDirectory(name string) (*os.File, error) {
	fd, err := unix.Openat2(int(d.root.Fd()), name, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// 暂存准入已串行化。预算锁只保护计数，不能跨流读取或目录同步。
func (d *docker) prepare(ctx context.Context, key string, s Spec, r Resources, u usage) error {
	if err := d.recoverPreparation(false); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(d.cfg.Root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), preparePrefix) {
			return fmt.Errorf("%w: 存在无准备记录的临时目录，请停服核查", ErrUnsafe)
		}
	}
	for _, name := range []string{key, cleanupPrefix + key, prepareRecord} {
		if _, err := os.Lstat(d.path("", name)); !errors.Is(err, os.ErrNotExist) {
			return errors.Join(ErrUnsafe, err)
		}
	}
	limits, err := d.stageLimits(key, s, r, u)
	if err != nil {
		return err
	}
	if err = d.space(u); err != nil {
		return err
	}
	b := &d.budget
	b.mu.Lock()
	err = b.charge(key, u, d.cfg.Stage.TotalBytes, d.cfg.Stage.TotalFiles)
	b.mu.Unlock()
	if err != nil {
		return err
	}
	p := &preparation{Owner: d.owner, Engine: d.engine, Key: key, Bytes: u.bytes, Files: u.files}
	if err = d.publishRecord(prepareRecord, p); err != nil {
		b.mu.Lock()
		b.release(key)
		b.mu.Unlock()
		return err
	}
	d.pending.Store(p)
	if err = d.root.Sync(); err != nil {
		return errors.Join(err, d.clearPreparation(p, false))
	}
	if err = unix.Mkdirat(int(d.root.Fd()), preparePrefix+key, 0700); err != nil {
		// 排他创建失败时，既有目录绝不能进入本次回滚。
		return errors.Join(err, d.clearPreparation(p, false))
	}
	err = d.stageAndPublish(ctx, p, s, u, limits)
	if err != nil {
		return errors.Join(err, d.resolve(p))
	}
	// 重命名成功后只做持久化收尾。即使这里失败，正式句柄仍可被列举。
	return d.clearPreparation(p, true)
}

func (d *docker) stageAndPublish(ctx context.Context, p *preparation, s Spec, u usage, limits []byte) error {
	root := int(d.root.Fd())
	name := preparePrefix + p.Key
	dir, err := d.openDirectory(name)
	if err != nil {
		return err
	}
	defer dir.Close()
	fd := int(dir.Fd())
	id, err := directoryStat(fd, "", unix.AT_EMPTY_PATH)
	if err != nil {
		return err
	}
	if st, e := dir.Stat(); e != nil || st.Mode().Perm() != 0700 {
		return errors.Join(ErrUnsafe, e)
	}
	if err = writeCredential(fd, "preparing", []byte(d.owner)); err != nil {
		return err
	}
	if err = writeCredential(fd, "limits", limits); err != nil {
		return err
	}
	if err = d.stage(ctx, d.path("", name), s, u); err != nil {
		return err
	}
	if err = d.checkMounts(name, s.Output); err != nil {
		return err
	}
	if err = dir.Sync(); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = unix.Renameat2(root, name, root, p.Key, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	d.budget.lookup(p.Key).target = id
	return nil
}

// 启动时从磁盘恢复，运行中只接受本实例已登记的记录。
func (d *docker) recoverPreparation(startup bool) error {
	p := d.pending.Load()
	if startup {
		body, err := d.readRecord(prepareRecord)
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		if err != nil {
			return err
		}
		p = new(preparation)
		if json.Unmarshal(body, p) != nil || !validKey.MatchString(p.Key) || p.Owner != d.owner || p.Engine != d.engine || p.Bytes < 0 || p.Files < 0 {
			return fmt.Errorf("%w: 准备记录损坏或归属不符", ErrUnsafe)
		}
		return d.resolve(p)
	}
	if p == nil {
		return nil
	}
	unlock, err := d.lockKey(p.Key)
	if err != nil {
		return err
	}
	defer unlock()
	if d.pending.Load() != p {
		return nil
	}
	return d.resolve(p)
}

// 显式清理或提交创建前，先完成同一句柄的发布收尾，避免准备与清理记录重叠。
func (d *docker) settlePublished(key string) error {
	if p := d.pending.Load(); p != nil && p.Key == key {
		return d.resolve(p)
	}
	return nil
}

func (d *docker) resolve(p *preparation) error {
	key := p.Key
	if !p.unlinked {
		body, err := d.readRecord(prepareRecord)
		var got preparation
		if err != nil || json.Unmarshal(body, &got) != nil || got != *p {
			return errors.Join(ErrUnsafe, err)
		}
	}
	if _, err := os.Lstat(d.path("", cleanupPrefix+key)); !errors.Is(err, os.ErrNotExist) {
		return errors.Join(ErrUnsafe, err)
	}
	tmp := preparePrefix + key
	id, te := d.directoryID(tmp)
	final, fe := d.directoryID(key)
	if te != nil && !errors.Is(te, unix.ENOENT) || fe != nil && !errors.Is(fe, unix.ENOENT) || te == nil && fe == nil {
		return errors.Join(ErrUnsafe, te, fe)
	}
	r := d.budget.lookup(key)
	if fe == nil {
		a, err := d.admission(key)
		if err != nil || a.StageBytes != p.Bytes || a.StageFiles != p.Files || !d.preparing(key) {
			return errors.Join(ErrUnsafe, err)
		}
		if err = d.checkMounts(key, a.OutputName); err != nil {
			return err
		}
		if r != nil {
			if r.target.Inode != 0 && r.target != final {
				return ErrUnsafe
			}
			r.target = final
		}
	} else {
		if r != nil && r.target.Inode != 0 {
			return ErrUnsafe
		}
		if te == nil {
			if err := d.rollbackTemp(p, id); err != nil {
				return err
			}
		}
	}
	return d.clearPreparation(p, fe == nil)
}

func (d *docker) rollbackTemp(p *preparation, id directoryIdentity) error {
	name := preparePrefix + p.Key
	entries, err := os.ReadDir(d.path("", name))
	if err != nil {
		// 默认权限过窄时，新建的空目录仍能由根的属主直接移除。
		if errors.Is(err, unix.EACCES) {
			return unix.Unlinkat(int(d.root.Fd()), name, unix.AT_REMOVEDIR)
		}
		return err
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "preparing":
			data, err := d.credential(name, "preparing")
			if err != nil || string(data) != d.owner {
				return errors.Join(ErrUnsafe, err)
			}
		case "limits":
			a, err := d.readAdmission(name, p.Key)
			if err != nil || a.StageBytes != p.Bytes || a.StageFiles != p.Files {
				return errors.Join(ErrUnsafe, err)
			}
		case "inputs", "outputs":
			if err := d.walkGroup(name, entry.Name(), func(string, unix.Stat_t) error { return nil }); err != nil {
				return err
			}
		default:
			return ErrUnsafe
		}
	}
	return d.removeTarget(name, id)
}

func (d *docker) clearPreparation(p *preparation, published bool) error {
	if !p.unlinked {
		if err := d.root.Sync(); err != nil {
			return err
		}
		if err := unix.Unlinkat(int(d.root.Fd()), prepareRecord, 0); err != nil {
			return err
		}
		p.unlinked = true
	}
	if err := d.root.Sync(); err != nil {
		return err
	}
	b := &d.budget
	b.mu.Lock()
	if !published && b.charged[p.Key] != nil {
		b.release(p.Key)
	}
	b.mu.Unlock()
	d.pending.Store(nil)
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
		if r != nil && r.target.Inode != 0 && !r.cleaning && r.intent == nil && d.preparing(k) {
			if _, e := d.admission(k); e != nil {
				unlock()
				return nil, errors.Join(ErrUnsafe, e)
			}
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
