// Package storage 提供不可变对象的流式存储。调用方负责授权和业务元数据。
package storage

import (
	"context"
	"errors"
	"io"
	"uuid"
)

var (
	// ErrInvalidKey 表示标识不符合小写、带连字符的 UUIDv4 格式。
	ErrInvalidKey = errors.New("invalid storage key")
	// ErrNotFound 表示正式对象不存在。
	ErrNotFound = errors.New("object not found")
	// ErrExists 表示发布目标已被占用，已有内容未被覆盖。
	ErrExists = errors.New("object already exists")
	// ErrBusy 表示已有实例持有根目录锁。
	ErrBusy = errors.New("storage root busy")
	// ErrInit 表示初始化失败，可能同时匹配 ErrBusy 或 ErrCleanup。
	ErrInit = errors.New("storage initialization failed")
	// ErrClosed 表示实例已经关闭。
	ErrClosed = errors.New("storage closed")
	// ErrUncertain 表示目录变更的持久性未获确认，调用方应按标识核对状态。
	ErrUncertain = errors.New("object durability uncertain")
	// ErrCleanup 表示临时资源清理或临时目录同步失败，可与其他错误同时出现。
	ErrCleanup = errors.New("temporary cleanup failed")
	// ErrUnsafe 表示文件类型、所有权或权限不符合存储要求。
	ErrUnsafe = errors.New("unsafe storage entry")
)

// Result 记录已发布对象的标识、实际字节数及小写十六进制 SHA-256。
type Result struct {
	Key    string
	Size   int64
	SHA256 string
}

// Info 描述正式对象当前的物理属性，大小以字节计。
type Info struct {
	Size int64
}

// Storage 支持并发调用。调用方为每个新对象生成独立的 uuid.NewV4().String()，
// 删除后也应避免复用。标识不能作为访问凭证。各操作在开始时检查上下文。
type Storage interface {
	// Put 不关闭输入。发布前检查取消，不能中断阻塞的 Read 或系统调用。
	// 发布冲突返回 ErrExists。非空结果标识表示已发布，即使同时返回错误。
	Put(ctx context.Context, key string, src io.Reader) (Result, error)
	// Open 在对象不存在时返回 ErrNotFound。调用方负责关闭流，后续读取独立于上下文。
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	// Stat 在对象不存在时返回 ErrNotFound。
	Stat(ctx context.Context, key string) (Info, error)
	// Delete 幂等删除指定对象，已打开的流仍可读取。
	Delete(ctx context.Context, key string) error
}

func validKey(key string) bool {
	if len(key) != 36 {
		return false
	}
	id, err := uuid.Parse(key)
	return err == nil && id[6]>>4 == 4 && id[8]>>6 == 2 && id.String() == key
}
