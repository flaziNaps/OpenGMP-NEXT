package access

import (
	"context"
	"errors"
	"time"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/delivery"
)

// Runner 是独占一个运行根的可信调用方，最多并发处理四次 Run。
type Runner struct {
	Local   rt.Runtime
	client  client
	slots   chan struct{}
	timeout time.Duration
}

// Open 打开本地实例。重连后由调用方核对 Local.List 和 Local.PreparedKeys，不自动执行命令。
func Open(ctx context.Context) (*Runner, error) {
	cfg, e := rt.LoadConfig()
	if e != nil {
		return nil, e
	}
	c, e := newClient(cfg.Stage.RunBytes)
	if e != nil {
		return nil, e
	}
	r, e := rt.New(ctx, cfg)
	if e != nil {
		return nil, e
	}
	return &Runner{Local: r, client: c, slots: make(chan struct{}, rt.MaxRunning), timeout: cfg.Timeout}, nil
}

// Close 在调用结束后释放客户端资源，保留容器和本地文件。
func (r *Runner) Close() error {
	r.client.http.CloseIdleConnections()
	return r.Local.Close()
}

func (r *Runner) prepare(ctx context.Context, t delivery.Ticket, s rt.Spec) (*rt.Prepared, error) {
	defer r.client.finish(t)
	if len(s.Inputs) != 0 {
		return nil, rt.ErrInvalid
	}
	if err := r.client.sources(ctx, t, &s); err != nil {
		return nil, err
	}
	return r.Local.Prepare(ctx, s)
}

// Run 消耗一张票，按可信命令执行一次。返回非空句柄时需保留结果或核对未决状态。
// 从创建到等待期间的超时和取消可用 errors.Is 判断，独立清退不延长执行期限。
// 确认终止后移除容器，结果由调用方通过 Local.OpenResult 和 Local.Cleanup 管理。
func (r *Runner) Run(ctx context.Context, t delivery.Ticket, s rt.Spec) (string, error) {
	if !delivery.UUID(t.ID) || len(t.Token) != 52 {
		return "", rt.ErrInvalid
	}
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	default:
		r.client.finish(t)
		return "", rt.ErrBusy
	}
	p, e := r.prepare(ctx, t, s)
	if e != nil {
		return "", e
	}
	run, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	key, e := p.Create(run)
	if e != nil {
		cause := run.Err()
		e = errors.Join(e, cause)
		if key != "" && cause != nil && !errors.Is(e, rt.ErrUnknown) {
			return key, errors.Join(e, r.Local.Cleanup(key))
		}
		return key, e
	}
	var state rt.State
	if e = r.Local.Start(run, key); e == nil {
		state, e = r.Local.Wait(run, key)
	}
	// Docker 可能只报告连接关闭。清退期间到期不能改写已确定的执行结果。
	if e != nil {
		e = errors.Join(e, run.Err())
	} else if state.ExitCode != 0 || state.OOM {
		e = errors.New("container failed")
	}
	cleanup, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	return key, errors.Join(e, Retire(cleanup, r.Local, key))
}

// Retire 显式停止并复核指定实例的容器，未确认的候选只允许核查和回收。
// 调用方需提供有界上下文，错误时保留现场。
func Retire(ctx context.Context, r rt.Runtime, key string) error {
	s, e := r.Inspect(ctx, key)
	if e != nil {
		if removeErr := r.Remove(ctx, key); removeErr != nil {
			return errors.Join(e, removeErr)
		}
		return nil
	}
	if s.Status == "running" {
		if e = r.Stop(ctx, key); e != nil {
			return e
		}
		if _, e = r.Wait(ctx, key); e != nil {
			return e
		}
	}
	return r.Remove(ctx, key)
}
