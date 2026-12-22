package runtime

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"time"

	"github.com/moby/moby/client"
)

// 不按引擎帧长分配缓冲。空通道表示丢弃，但仍计入总量。
func stream(ctx context.Context, r io.Reader, left int64, ch chan<- Chunk) error {
	var h [8]byte
	for {
		_, err := io.ReadFull(r, h[:])
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if h[0] != 1 && h[0] != 2 {
			return ErrUnsafe
		}
		size := int64(binary.BigEndian.Uint32(h[4:]))
		for size > 0 {
			if left <= 0 {
				return ErrLimit
			}
			b := make([]byte, min(size, left, 32<<10))
			if _, err = io.ReadFull(r, b); err != nil {
				return err
			}
			size -= int64(len(b))
			left -= int64(len(b))
			if ch != nil {
				select {
				case ch <- Chunk{Stderr: h[0] == 2, Data: b}:
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Second):
					return ErrLimit
				}
			}
		}
	}
}

func (d *docker) Logs(ctx context.Context, key string, follow bool, ch chan<- Chunk) error {
	if err := d.enter(); err != nil {
		return err
	}
	defer d.life.RUnlock()
	s, err := d.inspect(ctx, key)
	if err != nil {
		return err
	}
	r, err := d.api.ContainerLogs(ctx, s.ID, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: follow, Tail: "all"})
	if err != nil {
		return err
	}
	defer r.Close()
	return stream(ctx, r, d.cfg.StreamBytes, ch)
}

func (d *docker) Exec(ctx context.Context, key string, argv []string, ch chan<- Chunk) (Result, error) {
	if !validArgs(argv) {
		return Result{}, ErrInvalid
	}
	unlock, err := d.lock(key)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(ctx, d.cfg.Timeout)
	defer cancel()
	s, err := d.inspect(ctx, key)
	if err != nil {
		return Result{}, err
	}
	if s.Status != "running" {
		return Result{}, ErrState
	}
	if _, err = os.Stat(d.path(key, "ready")); err != nil {
		return Result{}, ErrUnknown
	}
	if !s.Baseline {
		return Result{}, ErrUnsafe
	}
	r, err := d.admitted(key)
	if err != nil {
		return Result{}, err
	}
	// 崩溃遗留标记禁止接管后再并行执行。此时只允许观察或显式停机。
	marker := d.path(key, "active")
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return Result{}, errors.Join(ErrUnknown, err)
	}
	if err = f.Close(); err != nil {
		return Result{}, err
	}
	e, err := d.api.ExecCreate(ctx, s.ID, client.ExecCreateOptions{Cmd: command(d.cfg, r.Limits, argv), User: user, AttachStdout: true, AttachStderr: true})
	if err != nil {
		return Result{}, errors.Join(err, os.Remove(marker))
	}
	result, err := d.run(ctx, e.ID, ch)
	if err != nil {
		// 连接中断不代表计算终止。用独立期限杀死整个执行单元并检查最终状态。
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_, killErr := d.api.ContainerKill(cleanup, s.ID, client.ContainerKillOptions{Signal: "SIGKILL"})
		state, checkErr := d.inspect(cleanup, key)
		err = errors.Join(ctx.Err(), err)
		if checkErr != nil || state.Status != "exited" {
			return result, errors.Join(ErrUnknown, err, killErr, checkErr)
		}
	}
	return result, errors.Join(err, os.Remove(marker))
}

func (d *docker) run(ctx context.Context, id string, ch chan<- Chunk) (Result, error) {
	conn, err := d.api.ExecAttach(ctx, id, client.ExecAttachOptions{})
	if err != nil {
		return Result{}, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, conn.Close)
	defer stop()
	if err = stream(ctx, conn.Reader, d.cfg.StreamBytes, ch); err != nil {
		return Result{}, err
	}
	for {
		state, err := d.api.ExecInspect(ctx, id, client.ExecInspectOptions{})
		if err != nil {
			return Result{}, err
		}
		if !state.Running {
			return Result{Exited: true, ExitCode: state.ExitCode}, nil
		}
		select {
		case <-ctx.Done():
			return Result{}, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}
