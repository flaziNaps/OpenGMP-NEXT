// Package access 在正式资产行锁内冻结交付清单并管理有限期读取授权。
package access

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/delivery"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/inputpath"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/file"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/model"
)

// Service 复用平台连接池和文件服务。
type Service struct {
	Pool  *pgxpool.Pool
	Files *file.Service
	// TicketMaxBytes 使用启动配置。直接构造时零值按相同规则读取环境。
	TicketMaxBytes int64
}

// Selection 接受三类资产，身份必须来自上游认证上下文。
type Selection struct{ Files, Datasets, Versions []string }

var unavailable = errors.New("object unavailable")
var denied = errors.New("access_denied")

func digest(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }

// Issue 仅供已认证的内部业务层调用，拒绝空集合、重复编号及任何不完整的交付。
func (s Service) Issue(ctx context.Context, owner string, q Selection) (delivery.Ticket, error) {
	limit := s.TicketMaxBytes
	if limit == 0 {
		var err error
		limit, err = config.LoadTicketMaxBytes()
		if err != nil {
			return delivery.Ticket{}, err
		}
	}
	n := len(q.Files) + len(q.Datasets) + len(q.Versions)
	if limit < 0 || !delivery.UUID(owner) || n == 0 || n > 2000 {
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
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	t := delivery.Ticket{Token: rand.Text() + rand.Text()}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var active bool
		if err := tx.QueryRow(ctx, "SELECT status='active' FROM users WHERE id=$1::text::uuid FOR SHARE", owner).Scan(&active); err != nil {
			return err
		}
		if !active {
			return denied
		}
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
 WHERE f.owner_id=$1::text::uuid AND f.status='READY' AND f.deleted_at IS NULL ORDER BY f.id,x.d,x.v,x.path LIMIT 2001 FOR UPDATE OF f`, owner, q.Files, q.Datasets, q.Versions)
		if e != nil {
			return e
		}
		defer rows.Close()
		var paths inputpath.Paths
		var bytes int64
		var records [][]any
		seen := map[string]bool{}
		for rows.Next() {
			var id, name, hash, path string
			var d, v *string
			var size int64
			if e = rows.Scan(&id, &name, &size, &hash, &d, &v, &path); e != nil {
				return e
			}
			if v == nil && !file.ValidName(name) || v != nil && !model.ValidPath(path) {
				return denied
			}

			switch {
			case v != nil:
				seen["v"+*v] = true
				path = "models/" + *v + "/" + path
			case d != nil:
				seen["d"+*d] = true
				path = "datasets/" + *d + "/" + name
			default:
				seen["f"+id] = true
				path = "files/" + id + "/" + name
			}
			if _, ok := paths.Add(path); !ok || size < 0 || size > limit-bytes || !delivery.ValidSHA(hash) {
				return denied
			}
			bytes += size
			records = append(records, []any{id, path, size, hash})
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
		e = tx.QueryRow(ctx, "INSERT INTO data_access(owner_id,digest,expires_at) VALUES($1::text::uuid,$2,clock_timestamp()+interval '30 minutes') RETURNING id::text", owner, digest(t.Token)).Scan(&t.ID)
		if e != nil {
			return e
		}
		var batch pgx.Batch
		for _, r := range records {
			batch.Queue(`INSERT INTO access_entries(file_id,path,size_bytes,sha256,access_id)
 VALUES($1::text::uuid,$2,$3,$4,$5::text::uuid)`, append(r, t.ID)...)
		}
		return tx.SendBatch(ctx, &batch).Close()
	})
	if err != nil {
		return delivery.Ticket{}, err
	}
	slog.Info("签发交付", "id", t.ID, "selections", n)
	return t, nil
}

// Revoke 按所有者关闭授权，已准入的独立句柄仍可读完。
func (s Service) Revoke(ctx context.Context, owner, id string) error {
	return s.close(ctx, id, "owner_id=$2::text::uuid", owner)
}

func (s Service) close(ctx context.Context, id, predicate string, value any) error {
	tag, e := s.Pool.Exec(ctx, "UPDATE data_access SET closed_at=coalesce(closed_at,clock_timestamp()) WHERE id=$1::text::uuid AND "+predicate, id, value)
	if e == nil && tag.RowsAffected() != 1 {
		return denied
	}
	if e == nil {
		slog.Info("交付关闭", "id", id)
	}
	return e
}

// Sweep 在五秒内最多处理五批历史，每批独立提交。文件删除准入不依赖扫描。
func (s Service) Sweep(ctx context.Context) error {
	return s.sweep(ctx, slog.Default())
}

func (s Service) sweep(parent context.Context, logger *slog.Logger) error {
	const batchSize = 100
	const maxBatches = 5
	start := time.Now()
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	var deleted int64
	var batches int
	reason := "limit"
	level := slog.LevelInfo
	var code string
	defer func() {
		logger.Log(parent, level, "交付历史清理", "deleted", deleted, "batches", batches, "elapsed", time.Since(start), "stop", reason, "sqlstate", code)
	}()
	for batches < maxBatches {
		var n int64
		// 级联删除仍可能等待子表锁。将剩余时间同时交给数据库，连接断开也不会无限等待。
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			ms := time.Until(deadline).Milliseconds()
			if ms < 1 {
				return context.DeadlineExceeded
			}
			if _, err := tx.Exec(ctx, "SELECT set_config('statement_timeout',$1,true)", strconv.FormatInt(ms, 10)); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `DELETE FROM data_access WHERE id IN (
 SELECT id FROM data_access WHERE coalesce(closed_at,expires_at)<statement_timestamp()-interval '1 day'
 ORDER BY coalesce(closed_at,expires_at),id LIMIT $1 FOR UPDATE SKIP LOCKED)`, batchSize)
			n = tag.RowsAffected()
			return err
		})
		if err != nil {
			level = slog.LevelWarn
			reason = "database_error"
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) {
				code = pgErr.Code
			}
			if ctx.Err() != nil {
				reason = ctx.Err().Error()
			} else if code == "57014" || errors.Is(err, context.DeadlineExceeded) {
				reason = "deadline"
			}
			return err
		}
		batches++
		deleted += n
		if n < batchSize {
			reason = "drained_or_locked"
			break
		}
	}
	return nil
}

const readable = " id=$1::text::uuid AND digest=$2 AND closed_at IS NULL AND expires_at>clock_timestamp()"

func (s Service) read(ctx context.Context, q delivery.Request, token string) (delivery.Reply, io.ReadCloser, error) {
	var reply delivery.Reply
	var stream io.ReadCloser
	var owner string
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if e := tx.QueryRow(ctx, "SELECT owner_id::text FROM data_access WHERE"+readable+" FOR SHARE", q.ID, digest(token)).Scan(&owner); e != nil {
			return e
		}
		if q.File != "" {
			// 授权行先于文件行。所有者来自授权，成员来自冻结清单，全程复用同一连接。
			var member bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM access_entries WHERE access_id=$1::text::uuid AND file_id=$2::text::uuid)", q.ID, q.File).Scan(&member); err != nil || !member {
				return denied
			}
			var e error
			stream, e = s.Files.OpenReady(ctx, tx, owner, q.File)
			if e != nil {
				if errors.Is(e, pgx.ErrNoRows) {
					return denied
				}
				return unavailable
			}
			// File 已持有 READY 行锁，所有冻结路径都必须与当前文件一致。
			var mismatch bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM access_entries e JOIN files f ON f.id=e.file_id
 WHERE e.access_id=$1::text::uuid AND e.file_id=$2::text::uuid AND (e.size_bytes,e.sha256) IS DISTINCT FROM (f.size_bytes,f.sha256))`, q.ID, q.File).Scan(&mismatch); err != nil || mismatch {
				return unavailable
			}
			// 等待文件锁期间票据可能到期，最后再用数据库时钟确认。
			return tx.QueryRow(ctx, "SELECT owner_id::text FROM data_access WHERE"+readable, q.ID, digest(token)).Scan(&owner)
		}
		rows, e := tx.Query(ctx, "SELECT file_id::text,path,size_bytes,sha256 FROM access_entries WHERE access_id=$1::text::uuid ORDER BY path", q.ID)
		if e != nil {
			return e
		}
		reply.Entries, e = pgx.CollectRows(rows, pgx.RowToStructByPos[delivery.Entry])
		if e != nil {
			return e
		}
		return tx.QueryRow(ctx, "SELECT owner_id::text FROM data_access WHERE"+readable, q.ID, digest(token)).Scan(&owner)
	})
	if err != nil && stream != nil {
		stream.Close()
		stream = nil
	}
	return reply, stream, err
}
