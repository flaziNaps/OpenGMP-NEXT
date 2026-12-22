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
	Image, OutputName       string
	Engine, Owner, Key      string
	Limits                  Resources
	Work, Temp, Output, Log int64
}

func (d *docker) admission(key string) (admission, error) {
	return d.readAdmission(key, key)
}

// 临时目录和正式目录中的凭据都绑定最终句柄。
func (d *docker) readAdmission(dir, key string) (admission, error) {
	var a admission
	b, err := d.credential(dir, "limits")
	if err != nil {
		return a, err
	}
	if err = json.Unmarshal(b, &a); err != nil {
		return a, err
	}
	if a.Image == "" || !filename.MatchString(a.OutputName) || a.Engine != d.engine || a.Owner != d.owner || a.Key != key || a.StageBytes < 0 || a.StageFiles < 0 {
		return a, ErrUnsafe
	}
	return a, nil
}

// 配置收紧后仍允许观察、停止与回收存量容器。
func (d *docker) admitted(key string) (admission, error) {
	a, err := d.admission(key)
	if err != nil {
		return admission{}, err
	}
	c := d.cfg
	if !slices.Contains(c.Trusted, a.Image) || !a.Limits.fits(c.Max) || a.Work != c.WorkBytes || a.Temp != c.TempBytes || a.Output != c.OutputBytes || a.Log != c.LogBytes {
		return admission{}, ErrUnsafe
	}
	return a, nil
}

func (d *docker) stageLimits(key string, s Spec, r Resources, left usage) ([]byte, error) {
	// 凭据绑定发布后的句柄，临时目录名不参与身份判定。
	return json.Marshal(admission{
		StageBytes: left.bytes, StageFiles: left.files,
		Image: s.Image, OutputName: s.Output, Engine: d.engine, Owner: d.owner, Key: key, Limits: r,
		Work: d.cfg.WorkBytes, Temp: d.cfg.TempBytes, Output: d.cfg.OutputBytes, Log: d.cfg.LogBytes,
	})
}

func (d *docker) stage(ctx context.Context, dir string, s Spec, left usage) error {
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
	if err := writeExclusive(output); err != nil {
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
	if err = d.settlePublished(key); err != nil {
		return err
	}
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
		if _, e := d.admission(key); e != nil {
			return errors.Join(ErrUnsafe, e)
		}
		return d.discard(key)
	}
	removed, err := d.credential(key, "removed")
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

func writeExclusive(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	return f.Close()
}

// 生命周期凭据只允许从本根内的单链接普通文件读取。
func (d *docker) credential(key, name string) ([]byte, error) {
	fd, err := unix.Openat2(int(d.root.Fd()), key+"/"+name, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || int(st.Uid) != os.Getuid() || st.Size > 4096 {
		return nil, errors.Join(ErrUnsafe, err)
	}
	return io.ReadAll(io.LimitReader(f, 4096))
}

// 只核验 Docker 实际绑定的源和顶层目录，输出目录只能含预声明文件。
func (d *docker) checkMounts(key, output string) error {
	for _, group := range []string{"inputs", "outputs"} {
		dir, err := d.openDirectory(key + "/" + group)
		if err != nil {
			return errors.Join(ErrUnsafe, err)
		}
		defer dir.Close()
		var st unix.Stat_t
		if err = unix.Fstat(int(dir.Fd()), &st); err != nil || int(st.Uid) != os.Getuid() || st.Mode&0777 != 0755 {
			return errors.Join(ErrUnsafe, err)
		}
		if group == "outputs" {
			names, e := dir.Readdirnames(2)
			if e != nil || len(names) != 1 || names[0] != output {
				return errors.Join(ErrUnsafe, e)
			}
			fd, e := unix.Openat2(int(dir.Fd()), output, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
			if e != nil {
				return errors.Join(ErrUnsafe, e)
			}
			defer unix.Close(fd)
			if e = unix.Fstat(fd, &st); e != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || int(st.Uid) != os.Getuid() || st.Mode&0777 != 0666 {
				return errors.Join(ErrUnsafe, e)
			}
		}
	}
	return nil
}
