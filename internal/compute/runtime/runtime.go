// Package runtime 提供单节点受控计算。调用者负责输入授权和结果保留。
package runtime

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"time"
)

// ErrInvalid 表示配置、资源或文件名不合法。
var ErrInvalid = errors.New("invalid runtime request")

// ErrUnsafe 表示安全条件或归属验证失败。
var ErrUnsafe = errors.New("unsafe runtime operation")

// ErrBusy 表示操作冲突或实例目录已被占用。
var ErrBusy = errors.New("runtime busy")

// ErrClosed 表示客户端已关闭。
var ErrClosed = errors.New("runtime closed")

// ErrUnknown 表示操作结果需要重新核对，禁止盲目重试。
var ErrUnknown = errors.New("runtime outcome uncertain")

// ErrState 表示容器状态不允许该操作。
var ErrState = errors.New("invalid container state")

// ErrLimit 表示输出总量或实时消费者积压超过边界。
var ErrLimit = errors.New("stream limit reached")

// ErrEngine 表示无法建立引擎连接。
var ErrEngine = errors.New("engine unavailable")

// ErrBudget 表示暂存数量、字节或磁盘余量不足。
var ErrBudget = errors.New("staging budget exceeded")

// Staging 限制输入和模型副本。总文件数包括空文件，字节按逻辑长度累计。
type Staging struct {
	InputBytes, ModelBytes, Inputs, Models      int64
	RunBytes, TotalBytes, TotalFiles, FreeBytes int64
}

// Resources 使用整核、十进制字节与进程数，三项必须同时指定。
type Resources struct{ CPU, MemoryBytes, PIDs int64 }

// Config 由受信部署方在初始化时提供，目录需预建并由当前用户独占。
type Config struct {
	Socket, Root, Instance string
	Stage                  Staging
	Trusted                []string
	// Default 是省略申请时的规格，Max 是管理员可调整的单容器上限。
	Default, Max                                             Resources
	WorkBytes, TempBytes, OutputBytes, LogBytes, StreamBytes int64
	Timeout                                                  time.Duration
}

// Defaults 返回部署默认值，镜像白名单默认为空。
func Defaults() Config {
	return Config{Socket: "/var/run/docker.sock", Root: "/srv/opengmp/compute", Instance: "local",
		Stage: Staging{InputBytes: 800_000_000, ModelBytes: 800_000_000, Inputs: 1000, Models: 1000,
			RunBytes: 5_000_000_000, TotalBytes: 10_000_000_000, TotalFiles: 10_000, FreeBytes: 1_000_000_000},
		Default: Resources{1, 1_000_000_000, 128}, Max: Resources{4, 8_000_000_000, 512},
		WorkBytes: 64 << 20, TempBytes: 16 << 20, OutputBytes: 64 << 20, LogBytes: 1 << 20, StreamBytes: 4 << 20, Timeout: 5 * time.Minute}
}

var filename = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._-]{0,95}$")
var pinned = regexp.MustCompile("^[a-z0-9][a-z0-9./_-]+@sha256:[0-9a-f]{64}$")

// Validate 在访问引擎前检查部署配置。
func (c Config) Validate() error {
	if !filename.MatchString(c.Instance) || !filepath.IsAbs(c.Socket) || !filepath.IsAbs(c.Root) || filepath.Clean(c.Root) != c.Root || c.Root == "/" || c.Timeout <= 0 || len(c.Trusted) == 0 {
		return ErrInvalid
	}
	for _, s := range c.Trusted {
		if !pinned.MatchString(s) {
			return ErrInvalid
		}
	}
	for _, n := range []int64{c.WorkBytes, c.TempBytes, c.OutputBytes, c.LogBytes, c.StreamBytes} {
		if n < 4096 || n > 1<<40 || n%4096 != 0 {
			return ErrInvalid
		}
	}
	b := c.Stage
	for _, v := range []int64{b.InputBytes, b.ModelBytes, b.RunBytes, b.TotalBytes, b.FreeBytes, b.Inputs, b.Models, b.TotalFiles} {
		if v <= 0 {
			return ErrInvalid
		}
	}
	// 保留原有技术保护范围，给纳核乘法、页对齐及引擎整数转换留足余量。
	// 部署管理员可以在此范围内调整 Max，具体申请仍受主机能力约束。
	technical := Resources{CPU: 1024, MemoryBytes: 1 << 50, PIDs: 1 << 30}
	if !c.Max.fits(technical) || !c.Default.fits(c.Max) {
		return ErrInvalid
	}
	return nil
}

func (r Resources) fits(m Resources) bool {
	return r.CPU > 0 && r.CPU <= m.CPU && r.MemoryBytes >= 6<<20 && r.MemoryBytes <= m.MemoryBytes && r.PIDs > 0 && r.PIDs <= m.PIDs
}

// Spec 指定主进程和受控文件，省略 Limits 时使用整套默认值。
type Spec struct {
	Image                      string
	Argv                       []string
	Limits                     *Resources
	Inputs, Models             map[string][]byte
	InputStreams, ModelStreams map[string]Source
	// BeforeStage 和 BeforeCreate 分别在首次写盘和引擎调用之前执行，失败中止创建。
	BeforeStage, BeforeCreate func(string) error
	Output                    string
}

// State 记录稳定句柄、实际容器和镜像身份。退出后 ExitCode 有效。
type State struct {
	// Baseline 仅表示引擎回读配置通过，内核限制另由容器内检查。
	Baseline bool
	// ExecPending 表示存在正在执行或尚未确认终止的命令标记。
	ExecPending              bool
	Key, ID, ImageID, Status string
	ExitCode                 int
	OOM                      bool
}

// Chunk 是独立的实时输出块。调用者负责持续接收，返回前不得关闭通道。
type Chunk struct {
	Stderr bool
	Data   []byte
}

// Result 仅在确认命令结束后将 Exited 置为真。
type Result struct {
	Exited   bool
	ExitCode int
}

// Runtime 只接受本实例生成的句柄。每个容器只启动一次，可串行执行多次命令。
// Exec 独占容器，取消、超时或输出异常会强制停止整个容器。
// Close 要求所有调用已返回，保留容器和文件。Remove 后才能显式清理文件。
type Runtime interface {
	Images(context.Context) ([]string, error)
	Exists(context.Context, string) (bool, error)
	Pull(context.Context, string) error
	// Create 出错仍可能返回有效句柄。ErrUnknown 表示创建结果未确认，
	// 必须保留句柄并核对 List 和 Inspect，禁止盲目重复创建。
	Create(context.Context, Spec) (string, error)
	Start(context.Context, string) error
	Inspect(context.Context, string) (State, error)
	List(context.Context) ([]State, error)
	Wait(context.Context, string) (State, error)
	// Exec 返回 ErrUnknown 时不能认定命令已终止，须观察容器并显式停止。
	// 管理进程退出会丢失本地超时计时器，遗留标记禁止冲突执行。
	Exec(context.Context, string, []string, chan<- Chunk) (Result, error)
	Logs(context.Context, string, bool, chan<- Chunk) error
	Stop(context.Context, string) error
	Remove(context.Context, string) error
	OpenResult(string, string) (io.ReadCloser, error)
	// Cleanup 重新确认原容器已消失才删除结果，无法联系引擎时保留现场。
	Cleanup(string) error
	Close() error
}
