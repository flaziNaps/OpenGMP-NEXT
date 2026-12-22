package platform_test

import (
	"context"
	"testing"
	"time"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/access"
)

// TestAccessSweep 核对同时间排序、级联规模和跨轮上限。
func TestAccessSweep(t *testing.T) {
	db, _ := infrastructure(t)
	f := fileFixture{db: db}
	s := access.Service{Pool: db}
	ctx := t.Context()
	checkFile(t, s.Sweep(ctx))
	f.exec(t, `INSERT INTO users(issuer,subject) VALUES('local','history');
 INSERT INTO data_access(owner_id,digest,expires_at,closed_at)
 SELECT id,sha256(x::bytea),expiry,closed FROM users CROSS JOIN (VALUES
 ('active',now()+interval '1 hour',NULL::timestamptz),
 ('closed',now()-interval '2 days',now()),
 ('recent',now()-interval '23 hours',NULL)) v(x,expiry,closed)`)
	for _, n := range []int{3, 100, 205, 505} {
		f.exec(t, `INSERT INTO data_access(id,owner_id,digest,expires_at)
 SELECT lpad(i::text,32,'0')::uuid,id,sha256(i::text::bytea),now()-interval '2 days'
 FROM users,generate_series(1,$1::int) i`, n)
		copies := 1
		if n == 205 {
			copies = 200
		}
		f.exec(t, `INSERT INTO access_entries SELECT id,gen_random_uuid(),i::text,0,repeat('a',64)
 FROM data_access,generate_series(1,$1::int) i WHERE coalesce(closed_at,expires_at)<now()-interval '1 day'`, copies)
		start := time.Now()
		checkFile(t, s.Sweep(ctx))
		t.Logf("history=%d copies=%d elapsed=%v", n, copies, time.Since(start))
		if n > 500 {
			f.assertDB(t, "SELECT count(*)=5 AND min(path)='1' AND min(access_id::text) LIKE '%0501' FROM access_entries")
			checkFile(t, s.Sweep(ctx))
		}
		f.assertDB(t, "SELECT count(*)=3 AND bool_and(coalesce(closed_at,expires_at)>now()-interval '1 day') FROM data_access")
		f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM access_entries)")
	}
}

// TestSweepRecovery 使第二批失败，并验证父行跳锁和级联等待期间的取消。
func TestSweepRecovery(t *testing.T) {
	db, _ := infrastructure(t)
	f := fileFixture{db: db}
	s := access.Service{Pool: db}
	ctx := t.Context()
	f.exec(t, `INSERT INTO users(issuer,subject) VALUES('local','history');
 INSERT INTO data_access(id,owner_id,digest,expires_at)
 SELECT lpad(i::text,32,'0')::uuid,id,sha256(i::text::bytea),now()-interval '2 days'
 FROM users,generate_series(1,205) i;
 INSERT INTO access_entries SELECT id,gen_random_uuid(),'x',0,repeat('a',64) FROM data_access;
 CREATE FUNCTION fail_batch() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF OLD.id::text LIKE '%0150' THEN RAISE EXCEPTION 'batch failure'; END IF; RETURN OLD; END $$;
 CREATE TRIGGER fail BEFORE DELETE ON data_access FOR EACH ROW EXECUTE FUNCTION fail_batch()`)
	if s.Sweep(ctx) == nil {
		t.Fatal("expected failure")
	}
	f.assertDB(t, "SELECT count(*)=105 AND min(access_id::text) LIKE '%0101' FROM access_entries")
	f.exec(t, "DROP TRIGGER fail ON data_access")
	tx, e := db.Begin(ctx)
	checkFile(t, e)
	defer tx.Rollback(ctx)
	_, e = tx.Exec(ctx, "SELECT FROM data_access ORDER BY id LIMIT 1 FOR UPDATE")
	checkFile(t, e)
	checkFile(t, s.Sweep(ctx))
	f.assertDB(t, "SELECT count(*)=1 AND min(id::text) LIKE '%0101' FROM data_access")
	checkFile(t, tx.Rollback(ctx))
	tx, e = db.Begin(ctx)
	checkFile(t, e)
	defer tx.Rollback(ctx)
	_, e = tx.Exec(ctx, "SELECT FROM access_entries FOR UPDATE")
	checkFile(t, e)
	short, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	if s.Sweep(short) == nil || time.Since(start) > time.Second {
		t.Fatal("unbounded lock wait")
	}
	f.assertDB(t, "SELECT count(*)=1 FROM data_access")
	start = time.Now()
	if s.Sweep(ctx) == nil || time.Since(start) < 4*time.Second || time.Since(start) > 6*time.Second {
		t.Fatal("round deadline", time.Since(start))
	}
	f.assertDB(t, "SELECT count(*)=1 FROM access_entries")
	stopped, stop := context.WithCancel(ctx)
	stop()
	if s.Sweep(stopped) == nil {
		t.Fatal("ignored cancellation")
	}
	checkFile(t, tx.Rollback(ctx))
	checkFile(t, s.Sweep(ctx))
	f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM access_entries)")
}
