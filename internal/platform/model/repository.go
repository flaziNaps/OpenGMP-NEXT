package model

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type resource struct {
	ID          string    `json:"id"`
	Type        string    `json:"type"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Category    string    `json:"category"`
	Tags        []string  `json:"tags"`
	Provider    string    `json:"provider"`
	ExternalID  string    `json:"external_model_id"`
	SourceURL   string    `json:"source_url"`
	Created     time.Time `json:"created_at"`
	Updated     time.Time `json:"updated_at"`
}

type version struct {
	ID          string     `json:"id"`
	ModelID     string     `json:"model_id"`
	Label       string     `json:"label"`
	Status      string     `json:"status"`
	Description string     `json:"description"`
	ExternalID  string     `json:"external_version_id"`
	Created     time.Time  `json:"created_at"`
	Updated     time.Time  `json:"updated_at"`
	Published   *time.Time `json:"published_at"`
}

type link struct {
	ID     string `json:"id"`
	FileID string `json:"file_id"`
	Path   string `json:"path"`
}

const modelColumns = "id::text,type,name,description,category,tags,provider,external_model_id,source_url,created_at,updated_at"
const versionColumns = "v.id::text,v.model_id::text,v.label,v.status,v.description,v.external_version_id,v.created_at,v.updated_at,v.published_at"
const linkColumns = "id::text,file_id::text,path"
const owned = " WHERE owner_id=$1::text::uuid AND id=$2::text::uuid AND deleted_at IS NULL"
const activeVersion = " WHERE v.model_id=$1::text::uuid AND v.id=$2::text::uuid AND v.deleted_at IS NULL"
const linked = " FROM model_version_files WHERE model_version_id=$1::text::uuid"

// Ready 检查模型及关联表的必要列是否已迁移。
func Ready(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `SELECT m.owner_id,m.type,m.name,m.description,m.category,m.tags,m.provider,m.external_model_id,
 m.source_url,m.created_at,m.updated_at,m.deleted_at,`+versionColumns+`,v.deleted_at,f.id,f.file_id,f.path,p.project_id
 FROM models m JOIN model_versions v ON v.model_id=m.id
 JOIN model_version_files f ON f.model_version_id=v.id
 JOIN project_model_versions p ON p.model_version_id=v.id LIMIT 0`)
	return err
}

func one[T any](ctx context.Context, tx pgx.Tx, sql string, args ...any) (T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		var zero T
		return zero, err
	}
	return pgx.CollectOneRow(rows, pgx.RowToStructByPos[T])
}

func findModel(ctx context.Context, tx pgx.Tx, r request, lock bool) (resource, error) {
	sql := "SELECT " + modelColumns + " FROM models" + owned
	if lock {
		sql += " FOR UPDATE"
	}
	m, err := one[resource](ctx, tx, sql, r.owner, r.id)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, modelMissing
	}
	return m, err
}

// 调用方须先验证有效模型的所有权。写入时父模型行锁稳定版本集合。
func findVersion(ctx context.Context, tx pgx.Tx, r request, lock bool) (version, error) {
	sql := "SELECT " + versionColumns + " FROM model_versions v" + activeVersion
	if lock {
		sql += " FOR UPDATE"
	}
	v, err := one[version](ctx, tx, sql, r.id, r.versionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, versionMissing
	}
	return v, err
}

func project(ctx context.Context, tx pgx.Tx, r request, lock bool) error {
	sql := "SELECT id FROM projects" + owned
	if lock {
		sql += " FOR UPDATE"
	}
	tag, err := tx.Exec(ctx, sql, r.owner, r.projectID)
	if err == nil && tag.RowsAffected() == 0 {
		return projectMissing
	}
	return err
}

type page[T any] struct {
	Items  []T   `json:"items"`
	Total  int64 `json:"total"`
	Limit  int64 `json:"limit"`
	Offset int64 `json:"offset"`
}

func paginate[T any](ctx context.Context, tx pgx.Tx, r request, columns, from, order string, args ...any) (any, error) {
	result := page[T]{Limit: r.limit, Offset: r.offset}
	if err := tx.QueryRow(ctx, "SELECT count(*)"+from, args...).Scan(&result.Total); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, "SELECT "+columns+from+" ORDER BY "+order+" LIMIT $"+strconv.Itoa(len(args)+1)+" OFFSET $"+strconv.Itoa(len(args)+2),
		append(args, r.limit, r.offset)...)
	if err != nil {
		return nil, err
	}
	result.Items, err = pgx.CollectRows(rows, pgx.RowToStructByPos[T])
	return result, err
}

func detail(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	return findModel(ctx, tx, r, false)
}

func versionDetail(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	if _, err := findModel(ctx, tx, r, false); err != nil {
		return nil, err
	}
	return findVersion(ctx, tx, r, false)
}

func listModels(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	return paginate[resource](ctx, tx, r, modelColumns, ` FROM models WHERE owner_id=$1::text::uuid AND deleted_at IS NULL
 AND ($2::text='' OR strpos(lower(name),lower($2))>0 OR strpos(lower(description),lower($2))>0
 OR strpos(lower(category),lower($2))>0 OR EXISTS(SELECT FROM unnest(tags) t WHERE strpos(lower(t),lower($2))>0))`,
		"updated_at DESC,id DESC", r.owner, r.term)
}

func listVersions(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	if _, err := findModel(ctx, tx, r, false); err != nil {
		return nil, err
	}
	return paginate[version](ctx, tx, r, versionColumns, " FROM model_versions v WHERE model_id=$1::text::uuid AND deleted_at IS NULL", "v.updated_at DESC,v.id DESC", r.id)
}

func listFiles(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	if _, err := versionDetail(ctx, tx, r); err != nil {
		return nil, err
	}
	return paginate[link](ctx, tx, r, linkColumns, linked, "path", r.versionID)
}

func listReferences(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	if err := project(ctx, tx, r, false); err != nil {
		return nil, err
	}
	return paginate[version](ctx, tx, r, versionColumns, ` FROM project_model_versions p JOIN model_versions v ON v.id=p.model_version_id
 JOIN models m ON m.id=v.model_id WHERE p.project_id=$1::text::uuid AND m.owner_id=$2::text::uuid
 AND m.deleted_at IS NULL AND v.deleted_at IS NULL AND v.status='PUBLISHED'`, "p.created_at DESC,v.id DESC", r.projectID, r.owner)
}
