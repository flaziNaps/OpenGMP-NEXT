package data

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type dataset struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Category    string    `json:"category"`
	Tags        []string  `json:"tags"`
	Source      string    `json:"source"`
	SourceURL   string    `json:"source_url"`
	License     string    `json:"license"`
	Created     time.Time `json:"created_at"`
	Updated     time.Time `json:"updated_at"`
	FileCount   int64     `json:"file_count"`
	Size        int64     `json:"size_bytes"`
}

type linkedFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size_bytes"`
}

type page struct {
	Items  any   `json:"items"`
	Total  int64 `json:"total"`
	Limit  int64 `json:"limit"`
	Offset int64 `json:"offset"`
}

type usage struct {
	Used  int64 `json:"used_bytes"`
	Quota int64 `json:"quota_bytes"`
}

// Ready 验证数据集及两张关联表的迁移是否可用。
func Ready(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `SELECT d.id,d.owner_id,d.name,d.description,d.category,d.tags,d.source,d.source_url,
 d.license,d.created_at,d.updated_at,d.deleted_at,df.file_id,pd.project_id
 FROM datasets d JOIN dataset_files df ON df.dataset_id=d.id
 JOIN project_datasets pd ON pd.dataset_id=d.id LIMIT 0`)
	return err
}

const active = " WHERE owner_id=$1::text::uuid AND id=$2::text::uuid AND deleted_at IS NULL"
const personal = " FROM datasets WHERE owner_id=$1::text::uuid AND deleted_at IS NULL"
const columns = "id,name,description,category,tags,source,source_url,license,created_at,updated_at"

// 先选中当前页，再一次聚合页内文件，避免对列表中的每一项单独查询。
func withStats(selection string) string {
	return `WITH selected AS (` + selection + `), stats AS (
 SELECT df.dataset_id,count(*) AS files,sum(f.size_bytes)::bigint AS bytes
 FROM selected d JOIN dataset_files df ON df.dataset_id=d.id
 JOIN files f ON f.id=df.file_id AND f.owner_id=$1::text::uuid AND f.status='READY'
 GROUP BY df.dataset_id
 )
 SELECT d.id::text,d.name,d.description,d.category,d.tags,d.source,d.source_url,d.license,d.created_at,d.updated_at,
 s.files,s.bytes FROM selected d JOIN stats s ON d.id=s.dataset_id
 ORDER BY d.updated_at DESC,d.id DESC`
}

func scanDataset(row pgx.Row) (dataset, error) {
	var d dataset
	err := row.Scan(&d.ID, &d.Name, &d.Description, &d.Category, &d.Tags, &d.Source, &d.SourceURL, &d.License, &d.Created, &d.Updated, &d.FileCount, &d.Size)
	d.Created = d.Created.UTC()
	d.Updated = d.Updated.UTC()
	return d, err
}

type queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func find(ctx context.Context, q queryer, owner, id string) (dataset, error) {
	return scanDataset(q.QueryRow(ctx, withStats("SELECT "+columns+" FROM datasets"+active), owner, id))
}

func (s service) detail(ctx context.Context, r request) (any, error) {
	return find(ctx, s.pool, r.owner, r.id)
}

func checkProject(ctx context.Context, tx pgx.Tx, r request, lock bool) error {
	sql := "SELECT 1 FROM projects" + active
	if lock {
		sql += " FOR UPDATE"
	}
	var one int
	err := tx.QueryRow(ctx, sql, r.owner, r.id).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return projectMissing
	}
	return err
}

func (s service) read(ctx context.Context, fn func(pgx.Tx) error) error {
	// 资源可见性、总数与列表内容须来自同一快照。
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
}

func (s service) list(ctx context.Context, r request) (any, error) {
	p := page{Limit: r.limit, Offset: r.offset}
	err := s.read(ctx, func(tx pgx.Tx) error {
		from := personal
		args := []any{r.owner}
		paging := " LIMIT $2 OFFSET $3"
		if r.id != "" {
			if err := checkProject(ctx, tx, r, false); err != nil {
				return err
			}
			from += " AND id IN (SELECT dataset_id FROM project_datasets WHERE project_id=$2::text::uuid)"
			args = append(args, r.id)
			paging = " LIMIT $3 OFFSET $4"
		}
		if err := tx.QueryRow(ctx, "SELECT count(*)"+from, args...).Scan(&p.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, withStats("SELECT "+columns+from+" ORDER BY updated_at DESC,id DESC"+paging), append(args, r.limit, r.offset)...)
		if err != nil {
			return err
		}
		p.Items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (dataset, error) { return scanDataset(row) })
		return err
	})
	return p, err
}

func (s service) files(ctx context.Context, r request) (any, error) {
	p := page{Limit: r.limit, Offset: r.offset}
	err := s.read(ctx, func(tx pgx.Tx) error {
		d, err := find(ctx, tx, r.owner, r.id)
		if err != nil {
			return err
		}
		p.Total = d.FileCount
		rows, err := tx.Query(ctx, `SELECT f.id::text,f.name,f.size_bytes FROM dataset_files df JOIN files f ON f.id=df.file_id
 WHERE f.owner_id=$1::text::uuid AND f.status='READY' AND df.dataset_id=$2::text::uuid
 ORDER BY f.id LIMIT $3 OFFSET $4`, r.owner, r.id, r.limit, r.offset)
		if err != nil {
			return err
		}
		p.Items, err = pgx.CollectRows(rows, pgx.RowToStructByPos[linkedFile])
		return err
	})
	return p, err
}

// 每个文件只保留一行，标记它是否已经在项目中。即使大小相同也按编号分别计量。
// PostgreSQL 对 bigint 使用精确 numeric 求和，结果受同一用户已用字节数约束。
func measure(ctx context.Context, tx pgx.Tx, r request, candidate string) (int64, int64, error) {
	var before, after int64
	err := tx.QueryRow(ctx, `WITH membership AS (
 SELECT dataset_id,true AS existing FROM project_datasets WHERE project_id=$2::text::uuid
 UNION ALL SELECT NULLIF($3::text,'')::uuid,false
 ), unique_files AS (
 SELECT df.file_id,bool_or(m.existing) AS existing FROM membership m
 JOIN datasets d ON d.id=m.dataset_id AND d.owner_id=$1::text::uuid AND d.deleted_at IS NULL
 JOIN dataset_files df ON df.dataset_id=d.id GROUP BY df.file_id
 )
 SELECT coalesce(sum(f.size_bytes) FILTER(WHERE u.existing),0)::bigint,coalesce(sum(f.size_bytes),0)::bigint
 FROM unique_files u JOIN files f ON f.id=u.file_id WHERE f.owner_id=$1::text::uuid AND f.status='READY'`, r.owner, r.id, candidate).Scan(&before, &after)
	return before, after, err
}

func (s service) quota(ctx context.Context, r request) (any, error) {
	result := usage{Quota: s.limits.ProjectQuota}
	err := s.read(ctx, func(tx pgx.Tx) error {
		if err := checkProject(ctx, tx, r, false); err != nil {
			return err
		}
		var err error
		result.Used, _, err = measure(ctx, tx, r, "")
		return err
	})
	return result, err
}
