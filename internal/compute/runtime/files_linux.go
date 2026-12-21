package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/unix"
)

type admission struct {
	StageBytes, StageFiles  int64
	Image                   string
	Engine, Owner, Key      string
	Limits                  Resources
	Work, Temp, Output, Log int64
}

func (d *docker) admission(key string) (admission, error) {
	var a admission
	b, err := os.ReadFile(d.path(key, "limits"))
	if err != nil {
		return a, err
	}
	if err = json.Unmarshal(b, &a); err != nil {
		return a, err
	}
	if a.Image == "" || (a.Engine != "" || a.Owner != "" || a.Key != "") && (a.Engine != d.engine || a.Owner != d.owner || a.Key != key) {
		return a, ErrUnsafe
	}
	return a, nil
}

// 旧记录只有在原容器仍能按完整 ID 和标签核验时才补写绑定。
func (d *docker) bindLegacy(key string) error {
	a, err := d.admission(key)
	if err != nil || a.Engine != "" {
		return err
	}
	a.Engine, a.Owner, a.Key = d.engine, d.owner, key
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	tmp := d.path(key, "limits.next")
	if err = os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, d.path(key, "limits"))
}

// 配置收紧后仍允许观察、停止与回收存量容器。
func (d *docker) admitted(key string) (Resources, error) {
	a, err := d.admission(key)
	if err != nil {
		return Resources{}, err
	}
	c := d.cfg
	if !slices.Contains(c.Trusted, a.Image) || !a.Limits.fits(c.Max) || a.Work != c.WorkBytes || a.Temp != c.TempBytes || a.Output != c.OutputBytes || a.Log != c.LogBytes {
		return Resources{}, ErrUnsafe
	}
	return a.Limits, nil
}

func (d *docker) stage(ctx context.Context, dir string, s Spec, r Resources, left usage) error {
	// 在读取来源之前保存整批预留，准备失败且无法发布清理记录时仍能重算。
	b, err := json.Marshal(admission{
		StageBytes: left.bytes, StageFiles: left.files,
		Image: s.Image, Engine: d.engine, Owner: d.owner, Key: filepath.Base(dir), Limits: r,
		Work: d.cfg.WorkBytes, Temp: d.cfg.TempBytes, Output: d.cfg.OutputBytes, Log: d.cfg.LogBytes,
	})
	if err != nil {
		return err
	}
	// 重算只读取完整的预留记录。进程在写入中退出时，按实际副本计量。
	tmp := filepath.Join(dir, "limits.next")
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	if err = os.Rename(tmp, filepath.Join(dir, "limits")); err != nil {
		return err
	}
	for _, group := range []string{"inputs", "outputs"} {
		path := filepath.Join(dir, group)
		if err := os.Mkdir(path, 0755); err != nil {
			return err
		}
		if err := os.Chmod(path, 0755); err != nil {
			return err
		}
	}
	if err := stageSources(ctx, filepath.Join(dir, "inputs"), s.Inputs, &left); err != nil {
		return err
	}
	// 父目录仅宿主可写，容器仅获得预声明文件的绑定挂载。
	output := filepath.Join(dir, "outputs", s.Output)
	if err := os.WriteFile(output, nil, 0600); err != nil {
		return err
	}
	if err := os.Chmod(output, 0666); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if left != (usage{}) {
		return ErrBudget
	}
	return nil
}

func (d *docker) OpenResult(key, name string) (io.ReadCloser, error) {
	if err := d.enter(); err != nil {
		return nil, err
	}
	defer d.life.RUnlock()
	if !validKey.MatchString(key) || !filename.MatchString(name) {
		return nil, ErrInvalid
	}
	// 先用 O_PATH 核验 inode，再通过固定描述符读取，避免打开设备或阻塞在 FIFO。
	fd, err := unix.Openat2(int(d.root.Fd()), key+"/outputs/"+name, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || int(st.Uid) != os.Getuid() {
		return nil, ErrUnsafe
	}
	return os.Open(fmt.Sprintf("/proc/self/fd/%d", fd))
}

func (d *docker) Cleanup(key string) error {
	unlock, err := d.lockKey(key)
	if err != nil {
		return err
	}
	defer unlock()
	r := d.budget.lookup(key)
	if r == nil {
		// 只有确实没有未结算占用且目标不存在时，才是幂等重试。
		if _, e := d.directoryID(key); !errors.Is(e, unix.ENOENT) {
			return ErrUnsafe
		}
		if _, e := os.Lstat(d.path("", cleanupPrefix+key)); !os.IsNotExist(e) {
			return ErrUnsafe
		}
		return nil
	}
	if r.intent != nil {
		return d.resumeCleanup(key, r)
	}
	if got, e := d.directoryID(key); e != nil || got != r.target {
		return errors.Join(ErrUnsafe, e)
	}
	if d.preparing(key) {
		// 旧的部分准备可能尚未写出 limits。已存在的绑定必须与本实例一致。
		if _, e := d.admission(key); e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
		return d.discard(key)
	}
	removed, err := os.ReadFile(d.path(key, "removed"))
	if err != nil {
		return errors.Join(ErrState, err)
	}
	id, err := d.recorded(key)
	if err != nil || id == "" || id != string(removed) {
		return errors.Join(ErrUnsafe, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err = d.absent(ctx, key, id); err != nil {
		return err
	}
	return d.beginCleanup(key, id)
}

// 目录层级只允许独占账号维护，容器从未得到父目录写权限。
// 在引擎解析绑定路径前重新比对设备、inode 和类型，拒绝离线替换。
func (d *docker) mountIdentity(key string) ([]byte, error) {
	var entries []string
	for _, base := range []string{"inputs", "outputs"} {
		start := len(entries)
		err := d.walkGroup(key, base, func(p string, st unix.Stat_t) error {
			entries = append(entries, fmt.Sprintf("%s:%d:%d:%d", p, st.Dev, st.Ino, st.Mode))
			return nil
		})
		if err != nil {
			return nil, err
		}
		if base == "outputs" && len(entries)-start != 2 {
			return nil, ErrUnsafe
		}
	}
	return json.Marshal(entries)
}
