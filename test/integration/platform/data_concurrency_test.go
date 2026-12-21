package platform_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type dataCall struct{ method, path, body string }

// 先在第三个事务锁定共同目标。只有两个 HTTP 请求均进入该事务的锁等待链后
// 才释放目标行，确保测试确实经历并发等待和快照更新。
func (f *fileFixture) compete(t *testing.T, table, id string, a, b dataCall, allowed ...[2]int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tx, err := f.db.Begin(ctx)
	checkFile(t, err)
	defer tx.Rollback(t.Context())
	target := pgx.Identifier{table}.Sanitize()
	tag, err := tx.Exec(ctx, "SELECT id FROM "+target+" WHERE id=$1::text::uuid FOR UPDATE", id)
	checkFile(t, err)
	if tag.RowsAffected() != 1 {
		t.Fatal("missing lock target")
	}
	type result struct {
		index int
		r     response
		err   error
	}
	ch := make(chan result, 2)
	for i, c := range []dataCall{a, b} {
		go func() {
			r, err := projectRequest(f.client, c.method, f.app.server.URL+"/api/v1"+c.path, f.headers, c.body)
			ch <- result{i, r, err}
		}()
	}
	for {
		var waiting int
		err := tx.QueryRow(ctx, `WITH RECURSIVE blocked(pid) AS (
 SELECT pg_backend_pid()
 UNION SELECT l.pid FROM pg_locks l JOIN blocked b ON b.pid=ANY(pg_blocking_pids(l.pid)) WHERE NOT l.granted
 ) SELECT count(*)-1 FROM blocked`).Scan(&waiting)
		if err != nil {
			t.Fatalf("waiting for two requests on %s: %v", table, err)
		}
		if waiting >= 2 {
			break
		}
	}
	checkFile(t, tx.Commit(ctx))
	var statuses [2]int
	for range 2 {
		res := <-ch
		checkFile(t, res.err)
		statuses[res.index] = res.r.status
	}
	for _, pair := range allowed {
		if statuses == pair {
			return
		}
	}
	t.Fatalf("unexpected race result %v, allowed %v", statuses, allowed)
}

// TestDataConcurrency 使用真实 PostgreSQL 行锁验证状态、数量和容量竞争。
func TestDataConcurrency(t *testing.T) {
	oneWins := [][2]int{{204, 409}, {409, 204}}
	t.Run("fileDelete", func(t *testing.T) {
		f := filesApp(t, nil)
		a, b := f.upload(t, "a"), f.upload(t, "b")
		x := f.dataset(t, a)
		f.compete(t, "files", b, dataCall{"POST", datasets + "/" + x + "/files", fileIDs(b)}, dataCall{"DELETE", "/files/" + b, ""}, [2]int{204, 409}, [2]int{404, 204})
		f.assertDB(t, `SELECT (status='READY' AND EXISTS(SELECT FROM dataset_files WHERE file_id=f.id))
 OR (status='DELETED' AND NOT EXISTS(SELECT FROM dataset_files WHERE file_id=f.id)) FROM files f WHERE id::text=$1`, b)
	})
	t.Run("datasetDelete", func(t *testing.T) {
		f := filesApp(t, nil)
		x := f.dataset(t, f.upload(t, "a"))
		p := f.projectPath(t, "gee")
		f.compete(t, "datasets", x, dataCall{"POST", p + datasets, ref(x)}, dataCall{"DELETE", datasets + "/" + x, ""}, [2]int{204, 409}, [2]int{404, 204})
		f.assertDB(t, `SELECT (deleted_at IS NULL)=EXISTS(SELECT FROM project_datasets) AND (deleted_at IS NULL)=EXISTS(SELECT FROM dataset_files) FROM datasets`)
	})
	t.Run("composition", func(t *testing.T) {

		f := filesApp(t, nil)
		x := f.dataset(t, f.upload(t, "a"))
		b := f.upload(t, "bb")
		p := f.projectPath(t, "gee")
		f.compete(t, "datasets", x, dataCall{"POST", p + datasets, ref(x)}, dataCall{"PUT", datasets + "/" + x + "/files", fileIDs(b)}, [2]int{204, 204})
		f.assertDB(t, `SELECT file_id::text=$1 AND EXISTS(SELECT FROM project_datasets) FROM dataset_files`, b)
	})
	for _, key := range []string{"duplicate", "DATA_MAX_DATASETS_PER_PROJECT"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("DATA_MAX_DATASETS_PER_PROJECT", "1")
			f := filesApp(t, nil)
			x, y := f.dataset(t, f.upload(t, "a")), f.dataset(t, f.upload(t, "b"))
			p := f.projectPath(t, "harness")
			outcomes := oneWins
			if key == "duplicate" {
				y = x
				outcomes = [][2]int{{204, 204}}
			}
			f.compete(t, "projects", strings.TrimPrefix(p, "/projects/"), dataCall{"POST", p + datasets, ref(x)}, dataCall{"POST", p + datasets, ref(y)}, outcomes...)
			f.assertDB(t, `SELECT count(*)=1 AND sum(size_bytes)=1 FROM project_datasets JOIN dataset_files USING(dataset_id) JOIN files ON file_id=id`)
		})
	}
	t.Run("projectDelete", func(t *testing.T) {
		f := filesApp(t, nil)
		x := f.dataset(t, f.upload(t, "a"))
		p := f.projectPath(t, "gee")
		f.compete(t, "projects", strings.TrimPrefix(p, "/projects/"), dataCall{"POST", p + datasets, ref(x)}, dataCall{"DELETE", p, ""}, [2]int{204, 204}, [2]int{404, 204})
		f.assertDB(t, "SELECT deleted_at IS NOT NULL AND NOT EXISTS(SELECT FROM project_datasets) FROM projects")
	})
	t.Run("lastFile", func(t *testing.T) {
		f := filesApp(t, nil)
		a, b := f.upload(t, "a"), f.upload(t, "b")
		x := f.dataset(t, a, b)
		path := datasets + "/" + x + "/files/"
		f.compete(t, "datasets", x, dataCall{"DELETE", path + a, ""}, dataCall{"DELETE", path + b, ""}, oneWins...)
		f.assertDB(t, "SELECT count(*)=1 FROM dataset_files")
	})
	t.Run("userCount", func(t *testing.T) {
		t.Setenv("DATA_MAX_DATASETS_PER_USER", "1")
		f := filesApp(t, nil)
		c := dataCall{"POST", datasets, createData(f.upload(t, "a"))}
		f.compete(t, "users", f.owner, c, c, [2]int{201, 409}, [2]int{409, 201})
		f.assertDB(t, "SELECT count(*)=1 AND (SELECT count(*) FROM dataset_files)=1 FROM datasets")
	})
	t.Run("fileCount", func(t *testing.T) {
		t.Setenv("DATA_MAX_FILES_PER_DATASET", "2")
		f := filesApp(t, nil)
		x := f.dataset(t, f.upload(t, "a"))
		path := datasets + "/" + x + "/files"
		f.compete(t, "datasets", x, dataCall{"POST", path, fileIDs(f.upload(t, "b"))}, dataCall{"POST", path, fileIDs(f.upload(t, "c"))}, oneWins...)
		f.assertDB(t, "SELECT count(*)=2 FROM dataset_files")
	})
	t.Run("reverseInput", func(t *testing.T) {
		f := filesApp(t, nil)
		a, b, c := f.upload(t, "a"), f.upload(t, "b"), f.upload(t, "c")
		x, y := f.dataset(t, a), f.dataset(t, a)
		f.compete(t, "files", min(b, c), dataCall{"POST", datasets + "/" + x + "/files", fileIDs(b, c)}, dataCall{"POST", datasets + "/" + y + "/files", fileIDs(c, b)}, [2]int{204, 204})
		f.assertDB(t, "SELECT count(*)=6 AND count(DISTINCT file_id)=3 FROM dataset_files")
	})
}
