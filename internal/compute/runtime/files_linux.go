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
	reserved := left
	for group, files := range map[string]map[string][]byte{"inputs": s.Inputs, "models": s.Models, "outputs": {s.Output: nil}} {
		path := filepath.Join(dir, group)
		if err := os.Mkdir(path, 0755); err != nil {
			return err
		}
		if err := os.Chmod(path, 0755); err != nil {
			return err
		}
		for name, data := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			if group != "outputs" {
				if left.files <= 0 || int64(len(data)) > left.bytes {
					return ErrBudget
				}
				left.bytes -= int64(len(data))
				left.files--
			}
			p := filepath.Join(path, name)
			if err := os.WriteFile(p, data, 0600); err != nil {
				return err
			}
			mode := os.FileMode(0444)
			// 父目录 0700，容器只获得单个文件的绑定挂载，不能替换目录项。
			if group == "outputs" {
				mode = 0666
			}
			if err := os.Chmod(p, mode); err != nil {
				return err
			}
		}
	}
	if left != (usage{}) {
		return ErrBudget
	}
	b, err := json.Marshal(admission{
		StageBytes: reserved.bytes, StageFiles: reserved.files,
		Image: s.Image, Engine: d.engine, Owner: d.owner, Key: filepath.Base(dir), Limits: r,
		Work: d.cfg.WorkBytes, Temp: d.cfg.TempBytes, Output: d.cfg.OutputBytes, Log: d.cfg.LogBytes,
	})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "limits"), b, 0600)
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
	unlock, err := d.lock(key)
	if err != nil {
		return err
	}
	defer unlock()
	dir := filepath.Join(d.cfg.Root, key)
	removed, err := os.ReadFile(filepath.Join(dir, "removed"))
	if err != nil {
		if _, e := os.Lstat(dir); errors.Is(e, os.ErrNotExist) {
			return nil
		}
		return errors.Join(ErrState, err)
	}
	// 历史版本的空标记不能证明原 ID 已消失。必须重新执行 Remove。
	id, err := d.recorded(key)
	if err != nil || id == "" || id != string(removed) {
		return errors.Join(ErrUnsafe, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err = d.absent(ctx, key, id); err != nil {
		return err
	}
	return d.discard(key)
}

// 目录层级只允许独占账号维护，容器从未得到父目录写权限。
// 在引擎解析绑定路径前重新比对设备、inode 和类型，拒绝离线替换。
func (d *docker) mountIdentity(key string) ([]byte, error) {
	var entries []string
	for _, base := range []string{"inputs", "models", "outputs"} {
		path := d.path(key, base)
		names, err := os.ReadDir(path)
		if err != nil {
			return nil, err
		}
		if base == "outputs" && len(names) != 1 {
			return nil, ErrUnsafe
		}
		paths := []string{base}
		for _, n := range names {
			if !filename.MatchString(n.Name()) {
				return nil, ErrUnsafe
			}
			paths = append(paths, base+"/"+n.Name())
		}
		for i, p := range paths {
			fd, err := unix.Openat2(int(d.root.Fd()), key+"/"+p, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
			if err != nil {
				return nil, err
			}
			var st unix.Stat_t
			err = unix.Fstat(fd, &st)
			unix.Close(fd)
			if err != nil {
				return nil, err
			}
			if int(st.Uid) != os.Getuid() || i == 0 && st.Mode&unix.S_IFMT != unix.S_IFDIR || i > 0 && (st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1) {
				return nil, ErrUnsafe
			}
			entries = append(entries, fmt.Sprintf("%s:%d:%d:%d", p, st.Dev, st.Ino, st.Mode))
		}
	}
	return json.Marshal(entries)
}
