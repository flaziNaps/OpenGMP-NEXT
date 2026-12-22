package platform_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestDeliveryUpgrade 只在独立空 schema 中构造旧版历史，逐一验证拒绝与排空。
func TestDeliveryUpgrade(t *testing.T) {
	db, _ := migratedInfrastructure(t, 6)
	f := fileFixture{db: db}
	ctx := t.Context()
	f.exec(t, `INSERT INTO users(issuer,subject) VALUES('local','test');
 INSERT INTO projects(owner_id,name,type) SELECT id,'p','gee' FROM users;
 INSERT INTO file_usage(user_id,used_bytes) SELECT id,3 FROM users;
 INSERT INTO files(id,owner_id,storage_key,original_name,name,media_type,reserved_bytes,status,size_bytes,sha256)
 SELECT gen_random_uuid(),id,gen_random_uuid(),'x','x','text/plain',0,'READY',3,repeat('a',64) FROM users;
 INSERT INTO datasets(owner_id,name) SELECT id,'d' FROM users;
 INSERT INTO dataset_files(dataset_id,file_id) SELECT d.id,f.id FROM datasets d,files f;
 INSERT INTO project_datasets(project_id,dataset_id) SELECT p.id,d.id FROM projects p,datasets d;
 INSERT INTO models(owner_id,type,name,provider,external_model_id) SELECT id,'EXTERNAL','m','legacy','old' FROM users;
 INSERT INTO model_versions(model_id,label,status,published_at) SELECT id,'v','PUBLISHED',now() FROM models;
 INSERT INTO model_version_files(model_version_id,file_id,path) SELECT v.id,f.id,'src/x' FROM model_versions v,files f;
 INSERT INTO project_model_versions(project_id,model_version_id) SELECT p.id,v.id FROM projects p,model_versions v;
 INSERT INTO data_access(owner_id,digest,recovery,expires_at) SELECT id,decode(repeat('11',32),'hex'),decode(repeat('22',32),'hex'),now()-interval '1 day' FROM users;
 INSERT INTO access_entries(access_id,file_id,path,size_bytes,sha256) SELECT a.id,f.id,'inputs/x',size_bytes,sha256 FROM data_access a,files f;`)
	f.exec(t, `UPDATE file_storage SET bound=true;
 UPDATE file_usage SET reserved_bytes=2,used_bytes=6;
 INSERT INTO files(id,owner_id,storage_key,original_name,name,media_type,reserved_bytes,status,size_bytes,sha256,deleted_at)
 SELECT gen_random_uuid(),id,gen_random_uuid(),'y',state,'text/plain',
 CASE WHEN state='UPLOADING' THEN 2 ELSE 0 END,state,
 CASE WHEN state LIKE 'DELET%' THEN 3 END, CASE WHEN state LIKE 'DELET%' THEN repeat('b',64) END,
 CASE WHEN state='DELETED' THEN now() END FROM users,unnest(ARRAY['FAILED','UPLOADING','DELETING','DELETED']) state;
 INSERT INTO models(owner_id,type,name) SELECT id,'MANAGED','managed' FROM users;
 INSERT INTO model_versions(model_id,label,status,published_at) SELECT id,'v','PUBLISHED',now() FROM models WHERE type='MANAGED';
 INSERT INTO model_version_files(model_version_id,file_id,path) SELECT v.id,f.id,'src/y' FROM model_versions v JOIN models m ON m.id=v.model_id,files f WHERE m.type='MANAGED' AND f.status='READY';
 INSERT INTO project_model_versions(project_id,model_version_id) SELECT p.id,v.id FROM projects p,model_versions v JOIN models m ON m.id=v.model_id WHERE m.type='MANAGED'`)
	snapshot := func() string {
		var data string
		for _, table := range strings.Fields("users projects file_usage file_storage files datasets dataset_files project_datasets models model_versions model_version_files project_model_versions") {
			var rows string
			checkFile(t, db.QueryRow(ctx, "SELECT jsonb_agg(to_jsonb(x) ORDER BY to_jsonb(x))::text FROM "+table+" x").Scan(&rows))
			data += rows
		}
		return data
	}
	before := snapshot()
	sql := migrationSQL(t, "6")
	for i, stmt := range []string{"", "UPDATE data_access SET runtime_key='old'", "UPDATE data_access SET state='GRANTED',container_id=repeat('a',64)"} {
		if stmt != "" {
			f.exec(t, stmt)
		}
		conn, e := db.Acquire(ctx)
		checkFile(t, e)
		_, e = conn.Exec(ctx, sql)
		_, rollback := conn.Exec(ctx, "ROLLBACK")
		conn.Release()
		checkFile(t, rollback)
		if e == nil || !strings.Contains(e.Error(), "legacy access not drained") {
			t.Fatal(e)
		}
		f.assertDB(t, "SELECT count(*)=1 FROM occupied_assets")
		f.assertDB(t, "SELECT count(*)=$1 FROM access_events", i+1)
		if snapshot() != before {
			t.Fatal("rejected upgrade modified business rows")
		}
	}
	// 夹具没有实际容器，模拟旧版核实终止后完成正常释放。
	f.exec(t, "UPDATE data_access SET state='RELEASED'")
	var frozen string
	checkFile(t, db.QueryRow(ctx, "SELECT jsonb_build_array(a.id,a.owner_id,a.digest,a.expires_at,a.changed_at,e.access_id,e.file_id,e.path,e.size_bytes,e.sha256)::text FROM data_access a JOIN access_entries e ON e.access_id=a.id").Scan(&frozen))
	f.exec(t, sql)
	f.assertDB(t, "SELECT jsonb_build_array(a.id,a.owner_id,a.digest,a.expires_at,a.closed_at,e.access_id,e.file_id,e.path,e.size_bytes,e.sha256)::text=$1 FROM data_access a JOIN access_entries e ON e.access_id=a.id", frozen)
	if snapshot() != before {
		t.Fatal("changed historical assets")
	}
	f.assertDB(t, `SELECT count(*)=1 AND bool_and(closed_at IS NOT NULL) FROM data_access JOIN access_entries ON access_id=id`)
	f.assertDB(t, `SELECT to_regclass('occupied_assets') IS NULL AND to_regclass('access_events') IS NULL AND to_regprocedure('record_access_event()') IS NULL`)
}

// schemaShape 忽略 schema 名称与已经删除的物理列槽，保留有效列顺序与外键动作。
func schemaShape(t *testing.T, db *pgxpool.Pool) string {
	t.Helper()
	var shape string
	checkFile(t, db.QueryRow(t.Context(), `
 WITH objects AS (SELECT * FROM pg_class WHERE relnamespace=quote_ident(current_schema())::regnamespace),
 definitions AS (
 SELECT 'relation '||relname||' '||relkind::text AS item FROM objects
 UNION ALL SELECT 'columns '||relname||' '||json_agg(json_build_array(attname,format_type(atttypid,atttypmod),
 attnotnull,attcollation,attidentity,attgenerated,pg_get_expr(adbin,adrelid)) ORDER BY attnum)::text
 FROM objects o JOIN pg_attribute ON attrelid=o.oid LEFT JOIN pg_attrdef d ON adrelid=attrelid AND adnum=attnum
 WHERE attnum>0 AND NOT attisdropped AND relkind='r' GROUP BY relname
 UNION ALL SELECT 'constraint '||relname||' '||conname||' '||pg_get_constraintdef(k.oid)||' '||convalidated
 FROM objects o JOIN pg_constraint k ON conrelid=o.oid
 UNION ALL SELECT pg_get_indexdef(oid) FROM objects WHERE relkind='i'
 UNION ALL SELECT pg_get_viewdef(oid) FROM objects WHERE relkind='v'
 UNION ALL SELECT pg_get_functiondef(oid) FROM pg_proc WHERE pronamespace=quote_ident(current_schema())::regnamespace
 UNION ALL SELECT pg_get_triggerdef(t.oid) FROM objects o JOIN pg_trigger t ON tgrelid=o.oid WHERE NOT tgisinternal)
 SELECT string_agg(replace(item,quote_ident(current_schema())||'.',''),E'\n' ORDER BY item) FROM definitions`).Scan(&shape))
	return shape
}

// TestDeliveryBaseline 将新库与保留的原始全链对照，误用入口不得更改已签发的票据。
func TestDeliveryBaseline(t *testing.T) {
	db, _ := infrastructure(t)
	old, _ := migratedInfrastructure(t, 7)
	if a, b := schemaShape(t, db), schemaShape(t, old); a != b {
		t.Fatalf("schema mismatch\n%s\n%s", a, b)
	}
	for _, pool := range []*pgxpool.Pool{db, old} {
		f := fileFixture{db: pool}
		f.assertDB(t, "SELECT count(*)=1 AND bool_and(singleton AND NOT bound AND id IS NOT NULL) FROM file_storage")
		f.exec(t, `INSERT INTO users(issuer,subject) VALUES('local','test');
 INSERT INTO data_access(owner_id,digest,expires_at,closed_at)
 SELECT id,sha256(i::text::bytea),now()+interval '1 hour',CASE WHEN i=1 THEN now() END FROM users,generate_series(1,2) i`)
		f.exec(t, migrationSQL(t, "7"))
		for _, source := range []string{"fresh", "6"} {
			if _, err := pool.Exec(t.Context(), migrationSQL(t, source)); err == nil {
				t.Fatal("accepted", source)
			}
		}
		f.exec(t, "CREATE TABLE access_events(dummy int)")
		if _, err := pool.Exec(t.Context(), migrationSQL(t, "7")); err == nil {
			t.Fatal("mixed schema accepted")
		}
		f.assertDB(t, "SELECT count(*)=2 AND count(closed_at)=1 FROM data_access")
	}
}

// TestDeliveryPreflight 验证恢复后的等价约束和各起点的拒绝原因。
func TestDeliveryPreflight(t *testing.T) {
	for _, version := range []int{6, 7} {
		source := strconv.Itoa(version)
		t.Run(source, func(t *testing.T) {
			db, _ := migratedInfrastructure(t, version)
			f := fileFixture{db: db}
			// 模拟 pg_restore 将数组整体转换改写为逐元素转换。
			f.exec(t, `ALTER TABLE projects DROP CONSTRAINT projects_type_check,
 ADD CONSTRAINT projects_type_check CHECK (type::text = ANY (ARRAY['harness'::varchar::text,'gee'::varchar::text]))`)
			reject := func(name, change, declared, reason string) {
				t.Run(name, func(t *testing.T) {
					ctx := t.Context()
					tx, err := db.Begin(ctx)
					checkFile(t, err)
					defer tx.Rollback(ctx)
					_, err = tx.Exec(ctx, change)
					checkFile(t, err)
					_, err = tx.Exec(ctx, migrationSQL(t, declared))
					if err == nil || !strings.Contains(err.Error(), reason) {
						t.Fatalf("migrate %s: got %v, want %q", declared, err, reason)
					}
				})
			}
			reject("noSchema", "SET LOCAL search_path TO nonexistent_delivery_schema", "fresh", "missing target schema")
			reject("nonempty", "SELECT 1", "fresh", "target schema is not empty")
			reject("missing", "ALTER TABLE access_entries DROP COLUMN sha256 CASCADE", source, "access_entries.sha256")
			other := strings.Replace(db.Config().ConnConfig.RuntimeParams["search_path"], "test_auth_", "other_", 1)
			reject("schema", `CREATE SCHEMA `+other+`;
 ALTER TABLE file_storage SET SCHEMA `+other+`;
 SELECT set_config('search_path', current_setting('search_path') || ', `+other+`', true)`, source, "file_storage.id")
			if source == "6" {
				reject("wrong", "SELECT 1", "7", "data_access.closed_at")
				reject("type", "ALTER TABLE data_access ALTER recovery TYPE text USING encode(recovery,'hex')", source, "data_access.recovery")
				reject("mixed", "ALTER TABLE data_access ADD closed_at timestamptz", source, "closed_at")
				reject("nullable", "ALTER TABLE data_access ALTER state DROP NOT NULL", source, "data_access.state")
				reject("trigger", "DROP TRIGGER access_changes ON data_access", source, "access_changes")
				reject("view", "DROP VIEW occupied_assets; CREATE TABLE occupied_assets(dummy int)", source, "occupied_assets")
				reject("events", "DROP TABLE access_events; CREATE TABLE access_events(dummy int)", source, "access_events.access_id")
				reject("eventFK", "ALTER TABLE access_events DROP CONSTRAINT access_events_access_id_fkey", source, "access_events.access_id")
				reject("legacyFK", "ALTER TABLE access_entries DROP CONSTRAINT access_entries_file_id_fkey", source, "access_entries.file_id")
			} else {
				reject("wrong", "SELECT 1", "6", "data_access.state")
				reject("events", "CREATE TABLE access_events(dummy int)", source, "access_events")
				reject("type", "ALTER TABLE access_entries ALTER sha256 TYPE varchar", source, "access_entries.sha256")
				reject("association", "ALTER TABLE access_entries ADD dataset_id uuid", source, "dataset_id")
				reject("state", "ALTER TABLE data_access ADD state text", source, "state")
				reject("fileFK", "ALTER TABLE access_entries ADD FOREIGN KEY(file_id) REFERENCES files", source, "file_id")
				reject("cascade", `ALTER TABLE access_entries DROP CONSTRAINT access_entries_access_id_fkey,
 ADD FOREIGN KEY(access_id) REFERENCES data_access`, source, "access_entries.access_id")
			}
			f.exec(t, migrationSQL(t, source))
		})
	}
}
