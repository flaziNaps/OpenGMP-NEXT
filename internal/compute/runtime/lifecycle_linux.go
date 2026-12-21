package runtime

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

var validKey = regexp.MustCompile("^[a-z2-7]{26}$")

// 不排队等待状态变换，避免过期请求在另一次执行结束后生效。
func (d *docker) lock(key string) (func(), error) {
	unlock, err := d.lockKey(key)
	if err != nil {
		return nil, err
	}
	// 清理开始后，不能再通过旧 Prepared 或其他状态变换重用该句柄。
	if r := d.budget.lookup(key); r != nil && (r.cleaning || r.intent != nil) {
		unlock()
		return nil, ErrState
	}
	return unlock, nil
}

func (d *docker) lockKey(key string) (func(), error) {
	if !validKey.MatchString(key) {
		return nil, ErrUnsafe
	}
	if err := d.enter(); err != nil {
		return nil, err
	}
	if _, busy := d.locks.LoadOrStore(key, true); busy {
		d.life.RUnlock()
		return nil, ErrBusy
	}
	return func() { d.locks.Delete(key); d.life.RUnlock() }, nil
}

func (d *docker) path(key, name string) string { return filepath.Join(d.cfg.Root, key, name) }

var validID = regexp.MustCompile("^[a-f0-9]{64}$")

// ready 是已登记的完整 ID。observed 只用于未收到创建响应时的观察与回收，不能启动。
func (d *docker) recorded(key string) (string, error) {
	if !validKey.MatchString(key) {
		return "", ErrUnsafe
	}
	if _, err := d.admission(key); err != nil {
		return "", errors.Join(ErrUnsafe, err)
	}
	for _, name := range []string{"ready", "observed"} {
		b, err := os.ReadFile(d.path(key, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !validID.Match(b) {
			return "", errors.Join(ErrUnsafe, err)
		}
		return string(b), nil
	}
	return "", nil
}

// 名称不参与归属判定。丢失创建响应时只接受唯一匹配的实例和句柄。
func (d *docker) candidate(ctx context.Context, key string) (string, error) {
	res, err := d.api.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return "", errors.Join(ErrUnknown, err)
	}
	var id string
	for _, item := range res.Items {
		if item.Labels[keyLabel] != key {
			continue
		}
		if id != "" || item.Labels[ownerLabel] != d.owner || !validID.MatchString(item.ID) {
			return "", ErrUnsafe
		}
		id = item.ID
	}
	return id, nil
}

func (d *docker) inspect(ctx context.Context, key string) (State, error) {
	id, err := d.recorded(key)
	if err != nil {
		return State{}, err
	}
	pending := id == ""
	if pending {
		if data, e := os.ReadFile(d.path(key, "creating")); e != nil || string(data) != d.owner {
			return State{}, ErrUnknown
		}
		id, err = d.candidate(ctx, key)
		if err != nil {
			return State{}, err
		}
		if id == "" {
			return State{}, ErrUnknown
		}
	}
	res, err := d.api.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return State{}, err
	}
	c := res.Container
	if c.ID != id || c.Config == nil || c.State == nil || c.Config.Labels[ownerLabel] != d.owner || c.Config.Labels[keyLabel] != key {
		return State{}, ErrUnsafe
	}
	if pending {
		// 对缺失 ready 的容器额外核对挂载源，防止接管复制标签的其他容器。
		matched := false
		for _, m := range c.Mounts {
			if m.Source == d.path(key, "inputs") && m.Destination == "/inputs" && !m.RW {
				matched = true
			}
		}
		if !matched {
			return State{}, ErrUnsafe
		}
	}
	_, activeErr := os.Stat(d.path(key, "active"))
	if activeErr != nil && !os.IsNotExist(activeErr) {
		return State{}, activeErr
	}
	// 引擎回读是启动与执行的前置条件。异常容器仍需允许显式停止和回收。
	h := c.HostConfig
	safe := h != nil && !h.Privileged && !h.AutoRemove && h.ReadonlyRootfs && h.NetworkMode == "none" && h.IpcMode == "private" && h.PidMode == "" &&
		c.Config.User == user && len(h.CapAdd) == 0 && slices.Contains(h.CapDrop, "ALL") && h.LogConfig.Type == "local" &&
		h.LogConfig.Config["max-size"] == strconv.FormatInt(d.cfg.LogBytes, 10) && h.LogConfig.Config["max-file"] == "2" && h.LogConfig.Config["compress"] == "false"
	return State{ExecPending: activeErr == nil, Baseline: safe, Key: key, ID: c.ID, ImageID: c.Image, Status: string(c.State.Status), ExitCode: c.State.ExitCode, OOM: c.State.OOMKilled}, nil
}

func (d *docker) Inspect(ctx context.Context, key string) (State, error) {
	if err := d.enter(); err != nil {
		return State{}, err
	}
	defer d.life.RUnlock()
	return d.inspect(ctx, key)
}

func (d *docker) List(ctx context.Context) ([]State, error) {
	if err := d.enter(); err != nil {
		return nil, err
	}
	defer d.life.RUnlock()
	res, err := d.api.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	var states []State
	for _, c := range res.Items {
		if c.Labels[ownerLabel] != d.owner {
			continue
		}
		s, err := d.inspect(ctx, c.Labels[keyLabel])
		if errdefs.IsNotFound(err) {
			return nil, errors.Join(ErrUnknown, err)
		}
		if err != nil {
			return nil, err
		}
		if s.ID != c.ID {
			return nil, ErrUnsafe
		}
		states = append(states, s)
	}
	return states, nil
}

func (d *docker) Start(ctx context.Context, key string) error {
	unlock, err := d.lock(key)
	if err != nil {
		return err
	}
	defer unlock()
	s, err := d.inspect(ctx, key)
	if err != nil {
		return err
	}
	if s.Status == "running" {
		return nil
	}
	if s.Status != "created" {
		return ErrState
	}
	if !s.Baseline {
		return ErrUnsafe
	}
	if _, err = os.Stat(d.path(key, "ready")); err != nil {
		return ErrUnsafe
	}
	if err = d.check(ctx); err != nil {
		return err
	}
	if _, err = d.admitted(key); err != nil {
		return err
	}
	expected, err := os.ReadFile(d.path(key, "mounts"))
	if err != nil {
		return errors.Join(ErrUnsafe, err)
	}
	actual, err := d.mountIdentity(key)
	if err != nil || !bytes.Equal(actual, expected) {
		return errors.Join(ErrUnsafe, err)
	}
	// 只串行化启动准入和提交。重连后计入本实例遗留进程及已提交但状态未明的启动。
	select {
	case d.starting <- struct{}{}:
		defer func() { <-d.starting }()
	case <-ctx.Done():
		return ctx.Err()
	}
	list, err := d.api.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return err
	}
	active := 0
	for _, item := range list.Items {
		if item.Labels[ownerLabel] != d.owner || item.State == "exited" || item.State == "dead" {
			continue
		}
		k := item.Labels[keyLabel]
		if !validKey.MatchString(k) {
			return ErrUnsafe
		}
		if item.State == "created" {
			if _, e := os.Lstat(d.path(k, "started")); os.IsNotExist(e) {
				continue
			}
		}
		active++
		if active >= MaxRunning {
			return ErrBusy
		}
	}
	// 即使启动响应丢失也不重放主进程。
	f, err := os.OpenFile(d.path(key, "started"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.Join(ErrUnknown, err)
	}
	if err = f.Close(); err != nil {
		return err
	}
	_, err = d.api.ContainerStart(ctx, s.ID, client.ContainerStartOptions{})
	if err != nil {
		return errors.Join(ErrUnknown, err)
	}
	return nil
}

func (d *docker) Wait(ctx context.Context, key string) (State, error) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		s, err := d.Inspect(ctx, key)
		if err != nil {
			return State{}, err
		}
		switch s.Status {
		case "exited", "dead":
			return s, nil
		case "running", "paused":
		default:
			return s, ErrState
		}
		select {
		case <-ctx.Done():
			return State{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (d *docker) Stop(ctx context.Context, key string) error {
	unlock, err := d.lock(key)
	if err != nil {
		return err
	}
	defer unlock()
	s, err := d.inspect(ctx, key)
	if err != nil {
		return err
	}
	if s.Status == "created" || s.Status == "exited" {
		return nil
	}
	if s.Status != "running" {
		return ErrState
	}
	seconds := 2
	_, err = d.api.ContainerStop(ctx, s.ID, client.ContainerStopOptions{Timeout: &seconds})
	if err != nil {
		return errors.Join(ErrUnknown, err)
	}
	return nil
}

// 仅对同一引擎的完整 ID 明确返回 NotFound 且无冲突标签时确认缺失。
func (d *docker) absent(ctx context.Context, key, id string) error {
	a, err := d.admission(key)
	if err != nil || a.Engine == "" {
		return errors.Join(ErrUnknown, err)
	}
	return d.confirmAbsent(ctx, key, id)
}

// 清理重试时原 limits 可能已删除，调用方须先核验根外记录中的引擎绑定。
func (d *docker) confirmAbsent(ctx context.Context, key, id string) error {
	if err := d.check(ctx); err != nil {
		return errors.Join(ErrUnknown, err)
	}
	_, err := d.api.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err == nil {
		return ErrState
	}
	if !errdefs.IsNotFound(err) {
		return errors.Join(ErrUnknown, err)
	}
	found, err := d.candidate(ctx, key)
	if err != nil {
		return err
	}
	if found != "" {
		return ErrUnsafe
	}
	return ctx.Err()
}

func (d *docker) Remove(ctx context.Context, key string) error {
	unlock, err := d.lock(key)
	if err != nil {
		return err
	}
	defer unlock()
	id, err := d.recorded(key)
	if err != nil {
		return err
	}
	s, err := d.inspect(ctx, key)
	if err == nil {
		if s.Status != "created" && s.Status != "exited" && s.Status != "dead" {
			return ErrState
		}
		found, e := d.candidate(ctx, key)
		if e != nil {
			return e
		}
		if found != s.ID {
			return ErrUnsafe
		}
		if id == "" {
			id = s.ID
			if e = os.WriteFile(d.path(key, "observed"), []byte(id), 0600); e != nil {
				return e
			}
		}
		if e = d.bindLegacy(key); e != nil {
			return e
		}
		if _, err = d.api.ContainerRemove(ctx, id, client.ContainerRemoveOptions{}); err != nil {
			return errors.Join(ErrUnknown, err)
		}
	} else if id == "" || !errdefs.IsNotFound(err) {
		return errors.Join(ErrUnknown, err)
	}
	if err = d.absent(ctx, key, id); err != nil {
		return err
	}
	return os.WriteFile(d.path(key, "removed"), []byte(id), 0600)
}
