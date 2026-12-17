package access

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/delivery"
)

// Manager 独占根目录，在可信应用内串行协调运行和终止，不向外暴露引擎。
type Manager struct {
	mu      sync.Mutex
	runtime rt.Runtime
	dir     string
	client  client
	timeout time.Duration
}

type record struct {
	delivery.Request
	Recovery string
	Phase    string
}

// Open 复用正式部署配置，启动后先收敛未完成的终止操作。
func Open(ctx context.Context) (*Manager, error) {
	c, e := newClient()
	if e != nil {
		return nil, e
	}
	cfg, e := rt.LoadConfig()
	if e != nil {
		return nil, e
	}
	r, e := rt.New(ctx, cfg)
	if e != nil {
		return nil, e
	}
	dir := filepath.Join(cfg.Root, ".access")
	if e = os.Mkdir(dir, 0700); e != nil && !os.IsExist(e) {
		r.Close()
		return nil, e
	}
	st, e := os.Lstat(dir)
	if e != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
		r.Close()
		return nil, rt.ErrUnsafe
	}
	m := &Manager{runtime: r, dir: dir, client: c, timeout: cfg.Timeout}
	m.Reconcile(ctx)
	return m, nil
}

// Close 在停止调用后交还根目录，不删除结果。
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.client.http.CloseIdleConnections()
	return m.runtime.Close()
}

// OpenResult 读取保留的单个输出。
func (m *Manager) OpenResult(key, name string) (io.ReadCloser, error) {
	return m.runtime.OpenResult(key, name)
}

// Cleanup 在业务方确认结果可丢弃后显式回收。
func (m *Manager) Cleanup(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	entries, e := os.ReadDir(m.dir)
	if e != nil {
		return e
	}
	for _, entry := range entries {
		if delivery.UUID(entry.Name()) {
			j, e := m.load(entry.Name())
			if e != nil || j.Key == key {
				return rt.ErrBusy
			}
		}
	}
	return m.runtime.Cleanup(key)
}

// 临时文件和目录均同步后才允许下一个外部副作用。
func (m *Manager) save(j record) error {
	b, e := json.Marshal(j)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(m.dir, ".pending-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(b)
	e = errors.Join(e, f.Sync(), f.Close())
	if e != nil {
		return e
	}
	if e = os.Rename(f.Name(), filepath.Join(m.dir, j.ID)); e != nil {
		return e
	}
	dir, e := os.Open(m.dir)
	if e != nil {
		return e
	}
	defer dir.Close()
	return dir.Sync()
}

func (m *Manager) load(id string) (record, error) {
	var j record
	path := filepath.Join(m.dir, id)
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() || st.Size() > 4096 || st.Mode().Perm() != 0600 {
		return j, rt.ErrUnsafe
	}
	b, e := os.ReadFile(path)
	if e != nil || json.Unmarshal(b, &j) != nil || j.ID != id || len(j.Recovery) != 52 {
		return j, rt.ErrUnsafe
	}
	return j, nil
}

// Run 只接受可信应用构造的主进程及输出声明。返回句柄供读取结果，失败时也不重放命令。
func (m *Manager) Run(ctx context.Context, t delivery.Ticket, s rt.Spec) (key string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !delivery.UUID(t.ID) || len(s.Inputs)+len(s.Models) > 0 {
		return "", rt.ErrInvalid
	}
	if _, e := os.Lstat(filepath.Join(m.dir, t.ID)); !os.IsNotExist(e) {
		return "", rt.ErrBusy
	}
	if e := m.client.sources(ctx, t, &s); e != nil {
		return "", e
	}
	j := record{Request: delivery.Request{ID: t.ID}, Recovery: t.Recovery(), Phase: "staging"}
	s.BeforeStage = func(k string) error {
		j.Key = k
		if e := m.save(j); e != nil {
			return e
		}
		_, e := m.client.call(ctx, "claim", j, t.Token)
		return e
	}
	s.BeforeCreate = func(k string) error { j.Phase = "creating"; return m.save(j) }
	defer func() {
		if j.Key == "" {
			// 预算等前置检查拒绝时尚无句柄，使用唯一尝试编号封闭未认领授权。
			j.Key = strings.ToLower(rand.Text())
			if e := m.save(j); e != nil {
				err = errors.Join(err, e)
				return
			}
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		err = errors.Join(err, m.finish(cleanup, j))
	}()
	key, err = m.runtime.Create(ctx, s)
	if err != nil {
		if key == "" && j.Key != "" {
			j.Phase = "staging"
			err = errors.Join(err, m.save(j))
		}
		return key, err
	}
	state, e := m.runtime.Inspect(ctx, key)
	if e != nil {
		return key, e
	}
	j.Container = state.ID
	j.Phase = "created"
	if e = m.save(j); e != nil {
		return key, e
	}
	reply, e := m.client.call(ctx, "grant", j, t.Token)
	if e != nil {
		reply, e = m.client.call(ctx, "status", j, "")
	}
	if e != nil || reply.State != "GRANTED" || reply.Container != state.ID {
		return key, refused
	}
	run, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	if e = m.runtime.Start(run, key); e != nil {
		return key, e
	}
	result, e := m.runtime.Wait(run, key)
	if e == nil && result.ExitCode != 0 {
		e = errors.New("nonzero container exit")
	}
	return key, e
}

func (m *Manager) finish(ctx context.Context, j record) error {
	switch j.Phase {
	case "staging":
		if e := rt.AbortStage(ctx, m.runtime, j.Key); e != nil {
			return e
		}
		reply, e := m.client.call(ctx, "abandon", j, "")
		if e != nil || reply.State != "RELEASED" && reply.State != "UNRELATED" {
			return refused
		}
		return os.Remove(filepath.Join(m.dir, j.ID))
	case "creating", "created", "removed":
		// 未知创建必须先找回实体；缺失名称或一次退出均不能作为终止证明。
		if state, e := m.runtime.Inspect(ctx, j.Key); e == nil {
			if j.Container != "" && j.Container != state.ID {
				return rt.ErrUnsafe
			}
			if state.Status == "running" {
				if e = m.runtime.Stop(ctx, j.Key); e != nil {
					return e
				}
			}
		}
		if e := m.runtime.Remove(ctx, j.Key); e != nil {
			return e
		}
		id, e := rt.RemovedID(m.runtime, j.Key)
		if e != nil || j.Container != "" && j.Container != id {
			return rt.ErrUnsafe
		}
		j.Container = id
	default:
		return rt.ErrUnsafe
	}
	if j.Phase != "removed" {
		j.Phase = "removed"
		if e := m.save(j); e != nil {
			return e
		}
	}
	status, e := m.client.call(ctx, "status", j, "")
	if e != nil {
		return e
	}
	if status.Container != "" && status.Container != j.Container {
		return rt.ErrUnsafe
	}
	if status.State != "RELEASED" {
		reply, e := m.client.call(ctx, "release", j, "")
		if e != nil || reply.State != "RELEASED" {
			return refused
		}
	}
	slog.Info("已核实终止并解除占用", "access_id", j.ID, "key", j.Key)
	return os.Remove(filepath.Join(m.dir, j.ID))
}

// Reconcile 只尝试终止和释放，不重放启动或命令。
func (m *Manager) Reconcile(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entries, e := os.ReadDir(m.dir)
	if e != nil {
		slog.Error("无法读取待核实记录")
		return
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		if !delivery.UUID(entry.Name()) {
			continue
		}
		j, e := m.load(entry.Name())
		if e == nil {
			child, cancel := context.WithTimeout(ctx, 40*time.Second)
			e = m.finish(child, j)
			cancel()
		}
		if e != nil {
			slog.Warn("保留待核实记录", "access_id", entry.Name(), "phase", j.Phase)
		}
	}
}
