// Package user 管理平台本地账号及其与门户身份的映射。
package user

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Role 表示由平台维护的账号角色。
type Role string

// Status 表示本地账号是否可用于建立或继续使用平台会话。
type Status string

const (
	// RoleUser 是新建本地账号的默认角色。
	RoleUser Role = "user"
	// RoleAdmin 是平台管理员角色。
	RoleAdmin Role = "admin"
	// Active 表示账号可以使用平台会话。
	Active Status = "active"
	// Disabled 表示账号的登录和已有会话均会被拒绝。
	Disabled Status = "disabled"
)

// Profile 保存门户提供的资料。缺失值在数据库中为空，在接口中返回 null。
type Profile struct {
	Username      *string `json:"username"`
	DisplayName   *string `json:"display_name"`
	Email         *string `json:"email"`
	EmailVerified *bool   `json:"email_verified"`
}

// User 代表本地账号。对外返回时隐藏账号状态，平台内部仍会用它判断是否放行。
type User struct {
	ID string `json:"id"`
	Profile
	Role   Role   `json:"role"`
	Status Status `json:"-"`
}

// Identity 代表已通过门户核验的身份。Issuer 是门户身份来源，Subject 是门户用户编号。
type Identity struct {
	Issuer       string
	Subject      string
	LegacyUserID *string
	Profile
}

// Repository 集中存放用户表的数据库操作，业务处理通过它读写用户资料。
type Repository struct {
	pool *pgxpool.Pool
}

// NewRepository 使用 Platform 管理的 PostgreSQL 连接池创建用户数据访问对象。
func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

const publicColumns = "id::text, username, display_name, email, email_verified, role, status"

// Upsert 用门户来源与用户编号匹配账号。这条数据库指令同时处理首次创建和以后更新，
// 并发登录时也只有一个本地账号。更新门户资料时保留平台自己的角色和账号状态。
func (r *Repository) Upsert(ctx context.Context, identity Identity) (User, error) {
	var u User
	row := r.pool.QueryRow(ctx, `
		INSERT INTO users (issuer, subject, legacy_user_id, username, display_name, email, email_verified)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (issuer, subject) DO UPDATE SET
			legacy_user_id = COALESCE(EXCLUDED.legacy_user_id, users.legacy_user_id),
			username = EXCLUDED.username,
			display_name = EXCLUDED.display_name,
			email = EXCLUDED.email,
			email_verified = EXCLUDED.email_verified,
			updated_at = clock_timestamp()
		RETURNING `+publicColumns,
		identity.Issuer, identity.Subject, identity.LegacyUserID, identity.Username,
		identity.DisplayName, identity.Email, identity.EmailVerified)
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.Email, &u.EmailVerified, &u.Role, &u.Status)
	return u, err
}

// Find 用平台用户编号查询当前资料、角色和状态。
func (r *Repository) Find(ctx context.Context, id string) (User, error) {
	var u User
	row := r.pool.QueryRow(ctx, "SELECT "+publicColumns+" FROM users WHERE id = $1::text::uuid", id)
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.Email, &u.EmailVerified, &u.Role, &u.Status)
	return u, err
}

// RecordLogin 只为仍然可用的账号更新最近登录时间，防止同步资料后账号被禁用却仍记录登录成功。
func (r *Repository) RecordLogin(ctx context.Context, id string) (bool, error) {
	result, err := r.pool.Exec(ctx, `
		UPDATE users SET last_login_at = clock_timestamp(), updated_at = clock_timestamp()
		WHERE id = $1::text::uuid AND status = 'active'`, id)
	return result.RowsAffected() == 1, err
}

// Ready 检查当前数据库连接能否访问用户表及服务所需的字段。
func (r *Repository) Ready(ctx context.Context) error {
	// 让数据库检查用户表和所需字段。LIMIT 0 表示只做结构检查，无需返回实际用户资料。
	_, err := r.pool.Exec(ctx, `SELECT id, issuer, subject, legacy_user_id, username,
		display_name, email, email_verified, role, status, created_at, updated_at, last_login_at FROM users LIMIT 0`)
	return err
}
