// Package file 管理用户私有文件、容量及与不可变对象之间的一致性。
package file

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/storage"
)

var (
	errIsolated    = errors.New("isolated file mismatch")
	errInvalid     = errors.New("invalid_file_request")
	errQuota       = errors.New("file_quota_exceeded")
	errSize        = errors.New("file_too_large")
	errBusy        = errors.New("upload_limit_reached")
	errSpace       = errors.New("insufficient_disk_space")
	errIO          = errors.New("file_storage_error")
	errConfirm     = errors.New("file_confirmation_failed")
	errReferenced  = errors.New("file_referenced")
	errDeleting    = errors.New("file_deleting")
	errConflict    = errors.New("file_state_conflict")
	errUnavailable = errors.New("file_unavailable")
)

// Objects 是文件服务所需的独占存储能力，包含部署校验、可用字节数和可定位读取。
type Objects interface {
	storage.Storage
	RollbackUpload(context.Context, string, string, int64) error
	Bind(string, bool) error
	Available() (int64, error)
	OpenSeek(context.Context, string) (io.ReadSeekCloser, error)
}

// Service 仅管理单个独占根目录，支持并发请求。
type Service struct {
	repo        repository
	objects     Objects
	cfg         config.File
	log         *slog.Logger
	operations  sync.RWMutex
	mu          sync.Mutex
	closed      bool
	active      map[string]int64
	total, disk int64
}

// New 在 Storage 临时区恢复后、开放路由前调用一次。配对、容量核对或系统性恢复失败时禁止启动。
// 调用方须在所有请求退出后关闭底层存储。
func New(ctx context.Context, pool *pgxpool.Pool, objects Objects, cfg config.File, logger *slog.Logger) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	s := &Service{repo: repository{pool}, objects: objects, cfg: cfg, log: logger, active: make(map[string]int64)}
	if err := s.repo.bind(ctx, objects.Bind); err != nil {
		return nil, err
	}
	if err := s.repo.checkUsage(ctx); err != nil {
		return nil, err
	}
	// 按主键推进，隔离的异常对象保留状态和容量，留给管理员复核。
	var after string
	for {
		owner, id, err := s.repo.pending(ctx, after)
		if errors.Is(err, pgx.ErrNoRows) {
			return s, s.repo.checkUsage(ctx)
		}
		if err != nil {
			return nil, err
		}
		after = id
		op, err := s.repo.lockState(ctx, owner, id)
		if err != nil {
			return nil, err
		}
		if op.reason == "" {
			op.reason = "interrupted"
		}
		if err = s.finish(ctx, op); err != nil {
			if errors.Is(err, errIsolated) || errors.Is(err, storage.ErrUnverified) {
				s.log.Error("文件已隔离，需复核", "id", id, "status", op.status)
				continue
			}
			s.log.Error("文件恢复失败", "id", id, "status", op.status)
			return nil, err
		}
		s.log.Info("文件恢复完成", "id", id, "from", op.status)
	}
}

// StopUploads 禁止新上传，已获得名额的请求由 HTTP 服务协调退出。
func (s *Service) StopUploads() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
}

func (s *Service) admit(owner string, n int64) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errUnavailable
	}
	if s.total >= s.cfg.Global || s.active[owner] >= s.cfg.PerUser {
		return nil, errBusy
	}
	free, err := s.objects.Available()
	if err != nil {
		return nil, errIO
	}
	// 保守地重复计入尚在写入的部分，避免并发请求使用同一份可用空间。
	if free < s.cfg.MinFree || free-s.cfg.MinFree-s.disk < n {
		return nil, errSpace
	}
	s.total++
	s.active[owner]++
	s.disk += n
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.total--
		s.disk -= n
		s.active[owner]--
		if s.active[owner] == 0 {
			delete(s.active, owner)
		}
	}), nil
}

// ValidName 检查原始名称和展示名称，禁止路径分量、控制字符和无效 UTF-8。
func ValidName(name string) bool {
	lower := strings.ToLower(name)
	if strings.Contains(lower, "%0d") || strings.Contains(lower, "%0a") {
		return false
	}
	return utf8.ValidString(name) && utf8.RuneCountInString(name) <= 255 &&
		strings.TrimSpace(name) != "" && name != "." && name != ".." &&
		!strings.ContainsAny(name, "/\\") && strings.IndexFunc(name, unicode.IsControl) < 0
}

type upload struct {
	name, original, media string
	limit                 int64
	src                   io.Reader
	complete              func() error
}

func (s *Service) upload(ctx context.Context, owner string, u upload) (record, error) {
	s.operations.RLock()
	defer s.operations.RUnlock()
	if !ValidName(u.original) || !ValidName(u.name) || u.limit < 0 {
		return record{}, errInvalid
	}
	op := operation{owner: owner, id: uuid.NewV4().String(), key: uuid.NewV4().String(), status: "UPLOADING", reserved: u.limit}
	// 预检只用于提前拒绝冲突，不能据此证明后续出现的对象归属。
	if _, err := s.objects.Stat(ctx, op.key); !errors.Is(err, storage.ErrNotFound) {
		return record{}, errIO
	}
	if err := s.repo.reserve(ctx, op, u.name, u.original, u.media, s.cfg.Quota); err != nil {
		s.log.Warn("容量预留未确认", "id", op.id, "quota", errors.Is(err, errQuota))
		if errors.Is(err, errQuota) {
			return record{}, err
		}
		// 登记可能已提交。仅在确认是本次操作后释放，暂时查不到的记录留给启动恢复。
		check, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		actual, e := s.repo.lockState(check, owner, op.id)
		if e == nil && actual.status == "UPLOADING" && actual.key == op.key {
			actual.reason = "registration"
			if e = s.finish(check, actual); e != nil {
				return record{}, e
			}
		}
		return record{}, errConfirm
	}
	s.log.Info("文件登记", "id", op.id, "status", op.status)
	res, err := s.objects.Put(ctx, op.key, storage.UploadSource{Reader: u.src, ID: op.id})
	if err == nil {
		err = u.complete()
		if err == nil && (res.Size != op.reserved || res.Key != op.key) {
			err = errIO
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		op.reason = uploadFailure(res, err)
		s.log.Warn("上传失败", "id", op.id, "reason", op.reason, "published", res.Key != "")
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		markErr := s.repo.markFailure(cleanup, op)
		if markErr != nil {
			actual, e := s.repo.lockState(cleanup, owner, op.id)
			if e == nil && actual.status == op.status && actual.key == op.key {
				if actual.reason == op.reason {
					markErr = nil
				} else if actual.reason == "" {
					markErr = s.repo.markFailure(cleanup, op)
				}
			}
		}
		if markErr != nil || errors.Is(err, storage.ErrCleanup) {
			return record{}, errConfirm
		}
		if e := s.finish(cleanup, op); e != nil {
			return record{}, e
		}
		switch {
		case errors.Is(err, errSize), errors.Is(err, errInvalid):
			return record{}, err
		case errors.Is(err, syscall.ENOSPC):
			return record{}, errSpace
		default:
			return record{}, errIO
		}
	}
	f, err := s.repo.settle(ctx, op, &res)
	if err == nil {
		s.log.Info("文件结算", "id", op.id, "status", f.Status)
		return f, nil
	}
	// 只有等待原事务结束并确认仍为 UPLOADING，才能回滚已发布对象。
	s.log.Warn("上传结算未确认", "id", op.id)
	check, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	actual, e := s.repo.lockState(check, owner, op.id)
	if e == nil && actual.key == op.key {
		switch actual.status {
		case "READY":
			return s.repo.find(check, owner, op.id)
		case "UPLOADING":
			actual.reason = "confirmation"
			if e = s.finish(check, actual); e != nil {
				return record{}, e
			}
		}
	}
	return record{}, errConfirm
}

// 冲突、目录持久性与临时清理是独立事实。组合码仍适配已有 failure_code 列。
func uploadFailure(result storage.Result, err error) string {
	var reason string
	switch {
	case result.Key == "" && errors.Is(err, storage.ErrExists):
		reason = "exists"
	case errors.Is(err, errSize):
		reason = "size"
	case errors.Is(err, errInvalid):
		reason = "multipart"
	case errors.Is(err, syscall.ENOSPC):
		reason = "disk_full"
	}
	for _, flag := range []struct {
		err  error
		name string
	}{{storage.ErrUncertain, "uncertain"}, {storage.ErrCleanup, "cleanup"}} {
		if errors.Is(err, flag.err) {
			if reason != "" {
				reason += "_"
			}
			reason += flag.name
		}
	}
	if reason == "" {
		return "upload_failed"
	}
	return reason
}

// finish 仅在操作或恢复独占该记录时执行。重试前等待原事务并核对对象归属。
func (s *Service) finish(ctx context.Context, op operation) error {
	if op.status == "DELETING" {
		info, err := s.objects.Stat(ctx, op.key)
		if err == nil && info.Size != op.size {
			return errIsolated
		}
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			return errIO
		}
	}
	err := s.finishOnce(ctx, op)
	if ctx.Err() != nil || (!errors.Is(err, errIO) && !errors.Is(err, errConfirm)) {
		return err
	}
	actual, e := s.repo.lockState(ctx, op.owner, op.id)
	if e != nil || actual.key != op.key || actual.status != op.status || actual.size != op.size || actual.reserved != op.reserved {
		return err
	}
	return s.finishOnce(ctx, op)
}

// 冲突对象不属于本次上传，不能执行物理删除。
func (s *Service) finishOnce(ctx context.Context, op operation) error {
	var removeErr error
	switch op.status {
	case "UPLOADING":
		switch op.reason {
		case "exists", "exists_cleanup", "exists_uncertain", "exists_uncertain_cleanup":
		// 无覆盖发布明确失败，正式对象属于其他操作。
		default:
			removeErr = s.objects.RollbackUpload(ctx, op.key, op.id, op.reserved)
		}
	case "DELETING":
		removeErr = s.objects.Delete(ctx, op.key)
	default:
		return errConflict
	}
	if errors.Is(removeErr, storage.ErrUnverified) {
		return storage.ErrUnverified
	}
	if removeErr != nil {
		s.log.Error("物理删除未确认", "id", op.id, "status", op.status)
		return errIO
	}
	f, err := s.repo.settle(ctx, op, nil)
	if err != nil {
		s.log.Error("容量结算未确认", "id", op.id, "from", op.status)
		expected := "FAILED"
		if op.status == "DELETING" {
			expected = "DELETED"
		}
		actual, e := s.repo.lockState(ctx, op.owner, op.id)
		if e != nil || actual.key != op.key || actual.status != expected {
			return errConfirm
		}
		f.Status = expected
	}
	s.log.Info("容量释放", "id", op.id, "status", f.Status)
	return nil
}

func (s *Service) remove(ctx context.Context, owner, id string) error {
	s.operations.RLock()
	defer s.operations.RUnlock()
	op, err := s.repo.beginDelete(ctx, owner, id)
	// 请求期限已尽时不再额外等待行锁。若意图已提交，DELETING 仍可恢复。
	if err != nil && ctx.Err() != nil {
		return errUnavailable
	}
	if errors.Is(err, errReferenced) {
		return err
	}
	check, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err != nil {
		actual, e := s.repo.lockState(check, owner, id)
		if e != nil {
			return e
		}
		switch actual.status {
		case "DELETING":
			// 重复请求不得抢占原操作，启动时统一重试。
			return errDeleting
		case "UPLOADING":
			return errConflict
		case "READY":
			return errConfirm
		default:
			return pgx.ErrNoRows
		}
	}
	s.log.Info("删除准入", "id", id, "status", op.status)
	return s.finish(check, op)
}

// recoverOne 仅供管理员重试单条未完成操作，不接受对象路径。活跃写入期间拒绝恢复。
func (s *Service) recoverOne(ctx context.Context, actor, id string) (err error) {
	defer func() { s.log.Info("管理员文件恢复", "actor", actor, "id", id, "success", err == nil) }()
	if !s.operations.TryLock() {
		return errConflict
	}
	defer s.operations.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	owner, err := s.repo.recoveryOwner(ctx, id)
	if err != nil {
		return err
	}
	op, err := s.repo.lockState(ctx, owner, id)
	if err != nil {
		return err
	}
	// 空标记可能是清理失败后写库失败。旧 exists 也可能丢失复合清理信号。
	// 只有独占启动完成临时区清理后，才允许处理这些记录。
	if op.status == "UPLOADING" && (op.reason == "" || op.reason == "exists" || strings.HasSuffix(op.reason, "cleanup")) {
		return errConflict
	}
	return s.finish(ctx, op)
}

func (s *Service) open(ctx context.Context, owner, id string) (record, io.ReadSeekCloser, error) {
	var f record
	var stream io.ReadSeekCloser
	err := pgx.BeginFunc(ctx, s.repo.pool, func(tx pgx.Tx) error {
		var e error
		f, stream, e = s.openReady(ctx, tx, owner, id)
		return e
	})
	if err != nil && stream != nil {
		stream.Close()
		stream = nil
	}
	return f, stream, err
}

// OpenReady 在调用方的授权事务内锁定本人 READY 文件。调用方须在事务结束后关闭句柄。
func (s *Service) OpenReady(ctx context.Context, tx pgx.Tx, owner, id string) (io.ReadCloser, error) {
	_, stream, err := s.openReady(ctx, tx, owner, id)
	return stream, err
}

func (s *Service) openReady(ctx context.Context, tx pgx.Tx, owner, id string) (record, io.ReadSeekCloser, error) {
	f, err := lockReady(ctx, tx, owner, id)
	if err != nil {
		return record{}, nil, err
	}
	stream, err := s.objects.OpenSeek(ctx, f.key)
	if err == nil {
		n, e := stream.Seek(0, io.SeekEnd)
		if e == nil && n == f.Size {
			if _, e = stream.Seek(0, io.SeekStart); e == nil {
				return f, stream, nil
			}
		}
		stream.Close()
	}
	s.log.Error("可用文件缺失或大小异常", "id", id)
	return record{}, nil, errIO
}
