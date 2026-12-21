// Package access 在正式资产行锁内冻结交付清单并管理执行许可。
package access

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/delivery"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/file"
)

// Service 复用平台连接池和文件服务。
type Service struct {
	Pool  *pgxpool.Pool
	Files *file.Service
}

// Selection 接受三类资产，身份必须来自上游认证上下文。
type Selection struct{ Files, Datasets, Versions []string }

var unavailable = errors.New("object unavailable")
var denied = errors.New("access_denied")

func digest(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }

// Issue 仅供已认证的内部业务层调用，拒绝空集合、重复编号及任何不完整的交付。
func (s Service) Issue(ctx context.Context, owner string, q Selection) (delivery.Ticket, error) {
	n := len(q.Files) + len(q.Datasets) + len(q.Versions)
	if !delivery.UUID(owner) || n == 0 || n > 2000 {
		return delivery.Ticket{}, denied
	}
	for _, ids := range [][]string{q.Files, q.Datasets, q.Versions} {
		seen := map[string]bool{}
		for _, id := range ids {
			if !delivery.UUID(id) || seen[id] {
				return delivery.Ticket{}, denied
			}
			seen[id] = true
		}
	}
	t := delivery.Ticket{Token: rand.Text() + rand.Text()}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// 所有组成写入先锁父实体。分语句读取锁后的最新关系，最后统一按文件编号加锁。
		locks := []struct {
			sql   string
			ids   []string
			count int
		}{
			{"SELECT id FROM datasets WHERE owner_id=$1::text::uuid AND deleted_at IS NULL AND id=ANY($2::text[]::uuid[]) ORDER BY id FOR UPDATE", q.Datasets, len(q.Datasets)},
			{`SELECT id FROM models WHERE owner_id=$1::text::uuid AND deleted_at IS NULL AND id IN
 (SELECT model_id FROM model_versions WHERE id=ANY($2::text[]::uuid[])) ORDER BY id FOR UPDATE`, q.Versions, -1},
			{`SELECT v.id FROM model_versions v JOIN models m ON m.id=v.model_id WHERE m.owner_id=$1::text::uuid AND m.deleted_at IS NULL
 AND v.deleted_at IS NULL AND v.status='PUBLISHED' AND v.id=ANY($2::text[]::uuid[]) ORDER BY v.id FOR UPDATE OF v`, q.Versions, len(q.Versions)},
		}
		for _, l := range locks {
			tag, e := tx.Exec(ctx, l.sql, owner, l.ids)
			if e != nil {
				return e
			}
			if l.count >= 0 && int(tag.RowsAffected()) != l.count {
				return denied
			}
		}
		rows, e := tx.Query(ctx, `SELECT f.id::text, f.name,f.size_bytes,f.sha256,x.d::text,x.v::text,x.path
 FROM (
 SELECT unnest($2::text[]::uuid[]) AS fid,NULL::uuid d,NULL::uuid v,'' path
 UNION ALL SELECT file_id,dataset_id,NULL,'' FROM dataset_files WHERE dataset_id=ANY($3::text[]::uuid[])
 UNION ALL SELECT file_id,NULL,model_version_id,path FROM model_version_files WHERE model_version_id=ANY($4::text[]::uuid[])
 ) x JOIN files f ON f.id=x.fid
 WHERE f.owner_id=$1::text::uuid AND f.status='READY' ORDER BY f.id,x.d,x.v,x.path LIMIT 2001 FOR UPDATE OF f`, owner, q.Files, q.Datasets, q.Versions)
		if e != nil {
			return e
		}
		defer rows.Close()
		var inputs, models delivery.Paths
		var records [][]any
		seen := map[string]bool{}
		for rows.Next() {
			var id, name, hash, path string
			var d, v *string
			var size int64
			if e = rows.Scan(&id, &name, &size, &hash, &d, &v, &path); e != nil {
				return e
			}
			if v == nil && !file.ValidName(name) {
				return denied
			}
			group, paths := "inputs/", &inputs
			switch {
			case v != nil:
				seen["v"+*v] = true
				group, paths = "models/", &models
				path = *v + "/" + path
			case d != nil:
				seen["d"+*d] = true
				path = "datasets/" + *d + "/" + name
			default:
				seen["f"+id] = true
				path = "files/" + id + "/" + name
			}
			if _, ok := paths.Add(path); !ok {
				return denied
			}
			records = append(records, []any{id, d, v, group + path, size, hash})
		}
		if e = rows.Err(); e != nil {
			return e
		}
		// 比较未过滤的总成员数，防止非法成员被连接条件静默丢弃。
		var total int
		e = tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM dataset_files WHERE dataset_id=ANY($1::text[]::uuid[]))+
 (SELECT count(*) FROM model_version_files WHERE model_version_id=ANY($2::text[]::uuid[]))`, q.Datasets, q.Versions).Scan(&total)
		if e != nil {
			return e
		}
		if len(seen) != n || len(records) != total+len(q.Files) || len(records) > 2000 {
			return denied
		}
		e = tx.QueryRow(ctx, "INSERT INTO data_access(owner_id,digest,recovery,expires_at) VALUES($1::text::uuid,$2,$3,clock_timestamp()+interval '30 minutes') RETURNING id::text", owner, digest(t.Token), digest(t.Recovery())).Scan(&t.ID)
		if e != nil {
			return e
		}
		var batch pgx.Batch
		for _, r := range records {
			batch.Queue(`INSERT INTO access_entries(file_id,dataset_id,version_id,path,size_bytes,sha256,access_id)
 VALUES($1::text::uuid,$2::text::uuid,$3::text::uuid,$4,$5,$6,$7::text::uuid)`, append(r, t.ID)...)
		}
		return tx.SendBatch(ctx, &batch).Close()
	})
	if err != nil {
		return delivery.Ticket{}, err
	}
	return t, nil
}

// Revoke 禁止新读取与首次许可。已认领的实例须由 Compute 核实终止。
func (s Service) Revoke(ctx context.Context, owner, id string) error {
	tag, e := s.Pool.Exec(ctx, `UPDATE data_access SET disabled=true,changed_at=clock_timestamp(),
 state=CASE WHEN runtime_key IS NULL THEN 'RELEASED' ELSE state END WHERE owner_id=$1::text::uuid AND id=$2::text::uuid`, owner, id)
	if e == nil && tag.RowsAffected() != 1 {
		return denied
	}
	return e
}

// Sweep 启动时及每分钟回收从未认领的过期授权。
func (s Service) Sweep(ctx context.Context) error {
	_, e := s.Pool.Exec(ctx, `UPDATE data_access SET state='RELEASED',changed_at=clock_timestamp()
 WHERE runtime_key IS NULL AND state='PREPARING' AND expires_at<=clock_timestamp()`)
	return e
}

const readable = " id=$1::text::uuid AND digest=$2 AND NOT disabled AND state='PREPARING' AND expires_at>clock_timestamp()"

func (s Service) read(ctx context.Context, q delivery.Request, token string) (delivery.Reply, io.ReadCloser, error) {
	var reply delivery.Reply
	var stream io.ReadCloser
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if e := tx.QueryRow(ctx, "SELECT state FROM data_access WHERE"+readable+" FOR SHARE", q.ID, digest(token)).Scan(&reply.State); e != nil {
			return e
		}
		if e := tx.QueryRow(ctx, "SELECT state FROM data_access WHERE"+readable, q.ID, digest(token)).Scan(&reply.State); e != nil {
			return e
		}
		if q.File != "" {
			// 授权行先于文件行。所有者来自授权，成员来自冻结清单，全程复用同一连接。
			var owner string
			if e := tx.QueryRow(ctx, `SELECT a.owner_id::text FROM data_access a
 WHERE a.id=$1::text::uuid AND EXISTS(SELECT FROM access_entries e WHERE e.access_id=a.id AND e.file_id=$2::text::uuid)`, q.ID, q.File).Scan(&owner); e != nil {
				return e
			}
			var e error
			stream, e = s.Files.OpenReady(ctx, tx, owner, q.File)
			if e != nil {
				if errors.Is(e, pgx.ErrNoRows) {
					return denied
				}
				return unavailable
			}
			// 等待文件锁期间票据可能到期，最后再用数据库时钟确认。
			return tx.QueryRow(ctx, "SELECT state FROM data_access WHERE"+readable, q.ID, digest(token)).Scan(&reply.State)
		}
		rows, e := tx.Query(ctx, "SELECT file_id::text,path,size_bytes,sha256 FROM access_entries WHERE access_id=$1::text::uuid ORDER BY path", q.ID)
		if e != nil {
			return e
		}
		reply.Entries, e = pgx.CollectRows(rows, pgx.RowToStructByPos[delivery.Entry])
		return e
	})
	if err != nil && stream != nil {
		stream.Close()
		stream = nil
	}
	return reply, stream, err
}

func (s Service) transition(ctx context.Context, op string, q delivery.Request, token, recovery string) (delivery.Reply, error) {
	var r delivery.Reply
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		// 等锁后再用实际时钟判断有效期，禁止事务开始时间为旧请求续期。
		var id string
		if e := tx.QueryRow(ctx, "SELECT id::text FROM data_access WHERE id=$1::text::uuid FOR UPDATE", q.ID).Scan(&id); e != nil {
			return e
		}
		if op == "abandon" {
			// 未发送 Create 的旧尝试先封闭迟到的认领。不同句柄已经认领时绝不改变它。
			var key string
			if e := tx.QueryRow(ctx, "SELECT coalesce(runtime_key,'') FROM data_access WHERE id=$1::text::uuid AND recovery=$2", id, digest(recovery)).Scan(&key); e != nil {
				return e
			}
			if key != "" && key != q.Key {
				r.State = "UNRELATED"
				return nil
			}
			return tx.QueryRow(ctx, "UPDATE data_access SET state='RELEASED',changed_at=clock_timestamp() WHERE id=$1::text::uuid AND container_id IS NULL RETURNING state", id).Scan(&r.State)
		}
		if op == "claim" {
			return tx.QueryRow(ctx, `UPDATE data_access SET runtime_key=$3,changed_at=clock_timestamp() WHERE`+readable+
				" AND recovery=$4 AND (runtime_key IS NULL OR runtime_key=$3) RETURNING state", id, digest(token), q.Key, digest(recovery)).Scan(&r.State)
		}
		if e := tx.QueryRow(ctx, `SELECT state,coalesce(container_id,'') FROM data_access WHERE id=$1::text::uuid AND runtime_key=$2 AND recovery=$3`, id, q.Key, digest(recovery)).Scan(&r.State, &r.Container); e != nil {
			return e
		}
		switch op {
		case "status":
			return nil
		case "grant":
			if r.State == "GRANTED" && r.Container == q.Container {
				return tx.QueryRow(ctx, "SELECT state FROM data_access WHERE id=$1::text::uuid AND digest=$2", id, digest(token)).Scan(&r.State)
			}
			return tx.QueryRow(ctx, `UPDATE data_access SET state='GRANTED',container_id=$3,changed_at=clock_timestamp() WHERE`+readable+" RETURNING state,container_id", id, digest(token), q.Container).Scan(&r.State, &r.Container)
		case "release":
			if r.Container != "" && r.Container != q.Container {
				return denied
			}
			if r.State == "RELEASED" {
				return nil
			}
			return tx.QueryRow(ctx, "UPDATE data_access SET state='RELEASED',container_id=$2,changed_at=clock_timestamp() WHERE id=$1::text::uuid RETURNING state", id, q.Container).Scan(&r.State)
		}
		return denied
	})
	return r, err
}
