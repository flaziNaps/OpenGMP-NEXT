package user

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

var (
	// ErrDisabled 表示本地账号已停用。
	ErrDisabled = errors.New("local user disabled")
	// ErrNotFound 表示会话引用的本地账号不存在。
	ErrNotFound = errors.New("local user not found")
)

// Service 负责本地账号的业务规则，数据库读写由 Repository 执行。
type Service struct {
	repo *Repository
}

// NewService 创建使用指定 Repository 持久化本地账号的服务。
func NewService(repo *Repository) *Service {
	return &Service{repo: repo}
}

// SyncIdentity 保存门户验证过的资料并检查本地账号状态。
func (s *Service) SyncIdentity(ctx context.Context, identity Identity) (User, error) {
	return requireActive(s.repo.Upsert(ctx, identity))
}

// Current 用会话里的用户编号找到本地账号，并确认账号仍然可用。
func (s *Service) Current(ctx context.Context, id string) (User, error) {
	u, err := s.repo.Find(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return requireActive(u, err)
}

// RecordLogin 在下发会话 Cookie 前记录最近登录时间，并核对账号仍可用。
func (s *Service) RecordLogin(ctx context.Context, id string) error {
	active, err := s.repo.RecordLogin(ctx, id)
	if err == nil && !active {
		return ErrDisabled
	}
	return err
}

// requireActive 先处理查询错误，再检查账号状态，避免把数据故障误当作账号禁用。
func requireActive(u User, err error) (User, error) {
	if err != nil {
		return User{}, err
	}
	if u.Status != Active {
		return User{}, ErrDisabled
	}
	return u, nil
}
