package file

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/storage"
)

type repository struct{ pool *pgxpool.Pool }

type record struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Original string    `json:"originalName"`
	Media    string    `json:"mediaType"`
	Size     int64     `json:"sizeBytes"`
	SHA      string    `json:"sha256"`
	Status   string    `json:"status"`
	Created  time.Time `json:"createdAt"`
	Updated  time.Time `json:"updatedAt"`
	key      string
}

type operation struct {
	owner, id, key, status, reason string
	reserved, size                 int64
}
type page struct {
	Items  []record `json:"items"`
	Limit  int64    `json:"limit"`
	Offset int64    `json:"offset"`
	Total  int64    `json:"total"`
}
type usage struct {
	Limit    int64 `json:"quotaBytes"`
	Used     int64 `json:"usedBytes"`
	Reserved int64 `json:"reservedBytes"`
}

const fields = "id::text,name,original_name,media_type,size_bytes,sha256,status,created_at,updated_at,storage_key::text"
const owned = " owner_id=$1::text::uuid AND id=$2::text::uuid "
const ready = owned + "AND status='READY'"

func scan(row pgx.Row) (record, error) {
	var f record
	err := row.Scan(&f.ID, &f.Name, &f.Original, &f.Media, &f.Size, &f.SHA, &f.Status, &f.Created, &f.Updated, &f.key)
	f.Created = f.Created.UTC()
	f.Updated = f.Updated.UTC()
	return f, err
}

func (r repository) find(ctx context.Context, owner, id string) (record, error) {
	return scan(r.pool.QueryRow(ctx, "SELECT "+fields+" FROM files WHERE"+ready, owner, id))
}

func (r repository) rename(ctx context.Context, owner, id, name string) (record, error) {
	return scan(r.pool.QueryRow(ctx, "UPDATE files SET name=$3,updated_at=clock_timestamp() WHERE"+ready+" RETURNING "+fields, owner, id, name))
}

func (r repository) list(ctx context.Context, owner string, limit, offset int64) (page, error) {
	p := page{Items: []record{}, Limit: limit, Offset: offset}
	const filter = " FROM files WHERE owner_id=$1::text::uuid AND status='READY'"
	// 总数和分页必须来自同一个快照，空页也要保留总数。
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT count(*)"+filter, owner).Scan(&p.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT "+fields+filter+" ORDER BY updated_at DESC,id DESC LIMIT $2 OFFSET $3", owner, limit, offset)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			f, err := scan(rows)
			if err != nil {
				return err
			}
			p.Items = append(p.Items, f)
		}
		return rows.Err()
	})
	return p, err
}

func (r repository) quota(ctx context.Context, owner string, limit int64) (usage, error) {
	u := usage{Limit: limit}
	err := r.pool.QueryRow(ctx, "SELECT used_bytes,reserved_bytes FROM file_usage WHERE user_id=$1::text::uuid", owner).Scan(&u.Used, &u.Reserved)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return u, err
}

func (r repository) reserve(ctx context.Context, op operation, name, original, media string, limit int64) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO file_usage(user_id) VALUES($1::text::uuid) ON CONFLICT DO NOTHING", op.owner); err != nil {
			return err
		}
		// 条件更新在等待同用户并发事务后重新判断，减法避免大容量加法溢出。
		tag, err := tx.Exec(ctx, `UPDATE file_usage SET reserved_bytes=reserved_bytes+$2,updated_at=clock_timestamp()
 WHERE user_id=$1::text::uuid AND $3::bigint-used_bytes-reserved_bytes >= $2`, op.owner, op.reserved, limit)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errQuota
		}
		_, err = tx.Exec(ctx, `INSERT INTO files(owner_id,id,storage_key,name,original_name,media_type,reserved_bytes,status)
 VALUES($1::text::uuid,$2::text::uuid,$3::text::uuid,$4,$5,$6,$7,'UPLOADING')`, op.owner, op.id, op.key, name, original, media, op.reserved)
		return err
	})
}

// settle 先按旧状态领取唯一结算权，再在同一事务内更新容量，任一步失败都回滚。
func (r repository) settle(ctx context.Context, op operation, result *storage.Result) (record, error) {
	var f record
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var err error
		var delta int64
		switch {
		case op.status == "DELETING":
			delta = -op.size
			err = tx.QueryRow(ctx, `UPDATE files SET status='DELETED',deleted_at=now(),updated_at=now()
 WHERE `+owned+` AND status='DELETING' AND storage_key=$3::text::uuid AND size_bytes=$4 RETURNING status`, op.owner, op.id, op.key, op.size).Scan(&f.Status)
		case result == nil:
			err = tx.QueryRow(ctx, `UPDATE files SET status='FAILED',reserved_bytes=0,failure_code=$3,updated_at=now()
 WHERE `+owned+` AND status='UPLOADING' AND storage_key=$4::text::uuid AND reserved_bytes=$5 RETURNING status`, op.owner, op.id, op.reason, op.key, op.reserved).Scan(&f.Status)
		default:
			delta = result.Size
			f, err = scan(tx.QueryRow(ctx, `UPDATE files SET status='READY',reserved_bytes=0,size_bytes=$3,sha256=$4,updated_at=now()
 WHERE `+owned+` AND status='UPLOADING' AND reserved_bytes = $3 AND storage_key=$5::text::uuid RETURNING `+fields, op.owner, op.id, result.Size, result.SHA256, op.key))
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE file_usage SET reserved_bytes=reserved_bytes-$2,used_bytes=used_bytes+$3,
 updated_at=clock_timestamp() WHERE user_id=$1::text::uuid`, op.owner, op.reserved, delta)
		if err == nil && tag.RowsAffected() != 1 {
			return errConfirm
		}
		return err
	})
	return f, err
}

// lockState 等待上一次可能已提交的 UPDATE 结束，禁止依据旧快照回滚已发布文件。
func (r repository) lockState(ctx context.Context, owner, id string) (operation, error) {
	op := operation{owner: owner, id: id}
	err := r.pool.QueryRow(ctx, `SELECT storage_key::text,status,reserved_bytes,coalesce(size_bytes,0),coalesce(failure_code,'')
 FROM files WHERE `+owned+` FOR UPDATE`, owner, id).Scan(&op.key, &op.status, &op.reserved, &op.size, &op.reason)
	return op, err
}

func (r repository) markFailure(ctx context.Context, op operation) error {
	tag, err := r.pool.Exec(ctx, "UPDATE files SET failure_code=$3,updated_at=now() WHERE"+owned+"AND status='UPLOADING' AND storage_key=$4::text::uuid", op.owner, op.id, op.reason, op.key)
	if err == nil && tag.RowsAffected() != 1 {
		return errConflict
	}
	return err
}

// beginDelete 与数据集、模型版本关联共用文件行锁。等待结束后用新快照检查引用，
// 仅在删除意图提交成功后才允许调用方删除对象。
func (r repository) beginDelete(ctx context.Context, owner, id string) (operation, error) {
	op := operation{owner: owner, id: id, status: "DELETING"}
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT storage_key::text,size_bytes FROM files WHERE"+ready+" FOR UPDATE", owner, id).Scan(&op.key, &op.size); err != nil {
			return err
		}
		var linked bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM dataset_files WHERE file_id=$1::text::uuid)
 OR EXISTS(SELECT FROM access_entries e JOIN data_access a ON a.id=e.access_id
 WHERE e.file_id=$1::text::uuid AND a.closed_at IS NULL AND a.expires_at>clock_timestamp())
 OR EXISTS(SELECT FROM model_version_files WHERE file_id=$1::text::uuid)`, id).Scan(&linked); err != nil {
			return err
		}
		if linked {
			return errReferenced
		}
		return tx.QueryRow(ctx, "UPDATE files SET status='DELETING',updated_at=now() WHERE"+ready+" RETURNING status", owner, id).Scan(&op.status)
	})
	return op, err
}

func (r repository) bind(ctx context.Context, bind func(string, bool) error) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var id string
		var bound, empty bool
		if err := tx.QueryRow(ctx, "SELECT id::text,bound,NOT EXISTS(SELECT FROM files) FROM file_storage FOR UPDATE").Scan(&id, &bound, &empty); err != nil {
			return err
		}
		if err := bind(id, !bound && empty); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE file_storage SET bound=true WHERE NOT bound")
		return err
	})
}

func (r repository) checkUsage(ctx context.Context) error {
	var mismatch bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS(
 SELECT FROM file_usage u LEFT JOIN (
 SELECT owner_id,sum(size_bytes) FILTER(WHERE status IN ('READY','DELETING')) used,
 sum(reserved_bytes) reserved FROM files GROUP BY owner_id
 ) f ON u.user_id=f.owner_id
 WHERE u.used_bytes<>coalesce(f.used,0) OR u.reserved_bytes<>coalesce(f.reserved,0))`).Scan(&mismatch)
	if err == nil && mismatch {
		return errors.New("file usage mismatch")
	}
	return err
}

func (r repository) pending(ctx context.Context, after string) (string, string, error) {
	var owner, id string
	err := r.pool.QueryRow(ctx, "SELECT owner_id::text,id::text FROM files WHERE status IN ('UPLOADING','DELETING') AND ($1::text='' OR id > NULLIF($1::text,'')::uuid) ORDER BY id LIMIT 1", after).Scan(&owner, &id)
	return owner, id, err
}

// 锁由外层事务持有至独立读句柄打开，避免与删除准入交错。
func lockReady(ctx context.Context, tx pgx.Tx, owner, id string) (record, error) {
	return scan(tx.QueryRow(ctx, "SELECT "+fields+" FROM files WHERE"+ready+" FOR SHARE", owner, id))
}

func (r repository) recoveryOwner(ctx context.Context, id string) (string, error) {
	var owner string
	err := r.pool.QueryRow(ctx, "SELECT owner_id::text FROM files WHERE id=$1::text::uuid AND deleted_at IS NULL", id).Scan(&owner)
	return owner, err
}

// Ready 检查文件迁移涉及的表和列，不扫描用户数据。
func Ready(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `SELECT f.id,f.owner_id,f.storage_key,f.original_name,f.name,f.media_type,f.size_bytes,
	f.sha256,f.reserved_bytes,f.status,f.failure_code,f.created_at,f.updated_at,f.deleted_at,
	u.user_id,u.used_bytes,u.reserved_bytes,u.updated_at,s.id,s.bound,a.closed_at,a.expires_at,a.digest,e.file_id,e.access_id,e.path,e.size_bytes,e.sha256
	FROM files f,file_usage u,file_storage s,data_access a,access_entries e LIMIT 0`)
	return err
}
