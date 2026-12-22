package runtime

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"
)

type docker struct {
	cfg               Config
	engine            string
	budget            stagingBudget
	api               *client.Client
	root              *os.File
	owner             string
	life              sync.RWMutex
	closed            bool
	locks             sync.Map
	staging, starting chan struct{}
	unfinished        string // 已发布但尚未交接的句柄，仅在 staging 内恢复。
	pending           string // 仅在持有 staging 时读写，指向尚未结算的预留。
}

// New 验证本机引擎能力并独占专用目录，不修改已运行的容器。
func New(ctx context.Context, c Config) (Runtime, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	c.Trusted = slices.Clone(c.Trusted)
	api, err := client.New(client.WithHost("unix://" + c.Socket))
	if err != nil {
		return nil, err
	}
	d := &docker{api: api, cfg: c, staging: make(chan struct{}, 1), starting: make(chan struct{}, 1)}
	if err = d.check(ctx); err != nil {
		api.Close()
		return nil, err
	}
	if err = d.acquire(); err != nil {
		d.Close()
		return nil, err
	}
	if err = d.recount(); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func (d *docker) check(ctx context.Context) error {
	info, err := d.api.Info(ctx, client.InfoOptions{})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrEngine, err)
	}
	i := info.Info
	if i.ID == "" || d.engine != "" && i.ID != d.engine {
		return ErrUnsafe
	}
	if d.engine == "" {
		d.engine = i.ID
	}
	security := strings.Join(i.SecurityOptions, ",")
	if i.OSType != "linux" || i.CgroupVersion != "2" || !i.MemoryLimit || !i.SwapLimit || !i.CPUCfsQuota || !i.PidsLimit || !slices.Contains(i.Plugins.Log, "local") ||
		!strings.Contains(security, "name=seccomp") || !strings.Contains(security, "name=apparmor") || strings.Contains(security, "rootless") || strings.Contains(security, "userns") {
		return fmt.Errorf("%w: incompatible engine %s (%s)", ErrUnsafe, i.ServerVersion, security)
	}
	return nil
}

func (d *docker) acquire() error {
	p := d.cfg.Root
	storage := os.Getenv("STORAGE_ROOT")
	if storage == "" {
		storage = "/srv/opengmp/storage"
	}
	storage = filepath.Clean(storage)
	if p == storage || strings.HasPrefix(p, storage+"/") || strings.HasPrefix(storage, p+"/") {
		return ErrUnsafe
	}
	if os.Getuid() == 0 || os.Getuid() == 65532 || os.Getpagesize() != 4096 {
		return ErrUnsafe
	}
	// Docker 按路径重新打开挂载源，只允许可信祖先或带粘滞位的临时目录。
	for a := p; ; a = filepath.Dir(a) {
		var st unix.Stat_t
		if err := unix.Lstat(a, &st); err != nil {
			return err
		}
		own := int(st.Uid) == os.Getuid()
		if st.Mode&unix.S_IFMT != unix.S_IFDIR || (!own && st.Uid != 0) || (st.Mode&0022 != 0 && st.Mode&unix.S_ISVTX == 0) || a == p && (!own || st.Mode&0777 != 0700) {
			return ErrUnsafe
		}
		if a == "/" {
			break
		}
	}
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	d.root = f
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.Join(ErrBusy, err)
	}
	var fs unix.Statfs_t
	if err = unix.Fstatfs(int(f.Fd()), &fs); err != nil || fs.Type != unix.EXT4_SUPER_MAGIC {
		return ErrUnsafe
	}
	marker := filepath.Join(p, ".runtime-"+d.cfg.Instance)
	var markerStat unix.Stat_t
	if e := unix.Lstat(marker, &markerStat); e == nil {
		if markerStat.Mode&unix.S_IFMT != unix.S_IFREG || int(markerStat.Uid) != os.Getuid() || markerStat.Nlink != 1 || markerStat.Size > 96 {
			return ErrUnsafe
		}
	} else if !errors.Is(e, unix.ENOENT) {
		return e
	}
	data, err := os.ReadFile(marker)
	if os.IsNotExist(err) {
		entries, e := f.ReadDir(1)
		if len(entries) > 0 {
			return ErrUnsafe
		}
		if e != nil && !errors.Is(e, io.EOF) {
			return e
		}
		data = []byte("v2-" + rand.Text())
		if err = os.WriteFile(marker, data, 0600); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if !strings.HasPrefix(string(data), "v2-") || !filename.Match(data) {
		return ErrUnsafe
	}
	var st unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &st); err != nil {
		return err
	}
	d.owner = fmt.Sprintf("%s-%s-%d-%d", d.cfg.Instance, data, st.Dev, st.Ino)
	return nil
}

func (d *docker) enter() error {
	d.life.RLock()
	if d.closed {
		d.life.RUnlock()
		return ErrClosed
	}
	return nil
}

func (d *docker) Close() error {
	if !d.life.TryLock() {
		return ErrBusy
	}
	defer d.life.Unlock()
	if d.closed {
		return nil
	}
	// 仅处理当前进程确定未交付且补偿未确认的那一项。失败时保留
	// 根锁和内存责任，调用方可在故障解除后重试 Close 或 Prepare。
	if key := d.unfinished; key != "" {
		if r := d.budget.lookup(key); r != nil && r.handoffUncertain {
			if err := d.cleanupLocked(key); err != nil {
				return err
			}
			d.unfinished = ""
		}
	}
	d.closed = true
	var err error
	if d.root != nil {
		err = d.root.Close()
	}
	return errors.Join(err, d.api.Close())
}

func (d *docker) Images(ctx context.Context) ([]string, error) {
	if err := d.enter(); err != nil {
		return nil, err
	}
	defer d.life.RUnlock()
	images, err := d.api.ImageList(ctx, client.ImageListOptions{})
	var ids []string
	for _, i := range images.Items {
		ids = append(ids, i.ID)
	}
	return ids, err
}

func (d *docker) Exists(ctx context.Context, ref string) (bool, error) {
	if err := d.enter(); err != nil {
		return false, err
	}
	defer d.life.RUnlock()
	if !slices.Contains(d.cfg.Trusted, ref) {
		return false, ErrUnsafe
	}
	_, err := d.api.ImageInspect(ctx, ref)
	if errdefs.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

func (d *docker) Pull(ctx context.Context, ref string) error {
	if err := d.enter(); err != nil {
		return err
	}
	defer d.life.RUnlock()
	if !slices.Contains(d.cfg.Trusted, ref) {
		return ErrUnsafe
	}
	r, err := d.api.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return err
	}
	defer r.Close()
	return r.Wait(ctx)
}
