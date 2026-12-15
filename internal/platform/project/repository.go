package project

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Project 是客户端打开项目时使用的基础元信息。
type Project struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Type        string    `json:"type"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type page struct {
	Items  []Project `json:"items"`
	Total  int64     `json:"total"`
	Limit  int       `json:"limit"`
	Offset int64     `json:"offset"`
}

type repository struct {
	pool *pgxpool.Pool
}

const projectColumns = "id::text, name, description, type, created_at, updated_at"

// 项目读取和写入共用所有者与软删除条件，使资源隔离在数据库中生效。
const ownedProject = " WHERE id = $1 AND owner_id = $2::text::uuid AND deleted_at IS NULL"
const ownedProjects = " WHERE owner_id = $1::text::uuid AND deleted_at IS NULL AND ($2::text IS NULL OR type = $2)"

func (r repository) create(ctx context.Context, ownerID, name, description, projectType string) (Project, error) {
	return scanProject(r.pool.QueryRow(ctx, `
		INSERT INTO projects (owner_id, name, description, type)
		VALUES ($1::text::uuid, $2, $3, $4)
		RETURNING `+projectColumns, ownerID, name, description, projectType))
}

func (r repository) list(ctx context.Context, ownerID string, projectType *string, limit int, offset int64) (page, error) {
	result := page{Items: make([]Project, 0, limit), Limit: limit, Offset: offset}
	// 总数和当前页使用同一快照，避免并发写入导致两次查询看到不同数据。
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM projects"+ownedProjects, ownerID, projectType).
			Scan(&result.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT "+projectColumns+" FROM projects"+ownedProjects+
			" ORDER BY updated_at DESC, id DESC LIMIT $3 OFFSET $4", ownerID, projectType, limit, offset)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			p, err := scanProject(rows)
			if err != nil {
				return err
			}
			result.Items = append(result.Items, p)
		}
		return rows.Err()
	})
	return result, err
}

func (r repository) find(ctx context.Context, ownerID string, id pgtype.UUID) (Project, error) {
	return scanProject(r.pool.QueryRow(ctx, "SELECT "+projectColumns+" FROM projects"+ownedProject, id, ownerID))
}

// update 用一条语句合并变更，缺省字段沿用当前行的值，从而保留并发请求对其他字段的修改。
func (r repository) update(ctx context.Context, ownerID string, id pgtype.UUID, name, description *string) (Project, error) {
	return scanProject(r.pool.QueryRow(ctx, `
		UPDATE projects SET
			name = COALESCE($3, name),
			description = COALESCE($4, description),
			updated_at = clock_timestamp()`+ownedProject+` RETURNING `+projectColumns, id, ownerID, name, description))
}

// delete 先更新项目取得行锁。后续语句能看到等待期间已提交的引用，
// 按 UUID 顺序锁定数据集，使解除引用与项目软删除同时生效。
func (r repository) delete(ctx context.Context, ownerID string, id pgtype.UUID) error {
	return pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		result, err := tx.Exec(ctx, "UPDATE projects SET deleted_at = clock_timestamp()"+ownedProject, id, ownerID)
		if err != nil {
			return err
		}
		if result.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		if _, err = tx.Exec(ctx, `SELECT d.id FROM datasets d JOIN project_datasets pd ON pd.dataset_id=d.id
 WHERE pd.project_id=$1 ORDER BY d.id FOR UPDATE OF d`, id); err != nil {
			return err
		}
		// 项目行锁阻止并发新增，解除引用不需要反向锁定模型。
		if _, err = tx.Exec(ctx, "DELETE FROM project_model_versions WHERE project_id=$1", id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "DELETE FROM project_datasets WHERE project_id=$1", id)
		return err
	})
}

func scanProject(row pgx.Row) (Project, error) {
	var p Project
	err := row.Scan(&p.ID, &p.Name, &p.Description, &p.Type, &p.CreatedAt, &p.UpdatedAt)
	// 对外统一使用 UTC，与数据库连接的时区设置无关。
	p.CreatedAt = p.CreatedAt.UTC()
	p.UpdatedAt = p.UpdatedAt.UTC()
	return p, err
}
