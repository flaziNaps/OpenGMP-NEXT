package platform_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	snapshot := func() string {
		var data string
		checkFile(t, db.QueryRow(ctx, `SELECT row_to_json(x)::text FROM (SELECT u,p,q,f,d,df,pd,m,v,mf,pv FROM
 users u, projects p, file_usage q, files f, datasets d, dataset_files df, project_datasets pd,
 models m, model_versions v, model_version_files mf, project_model_versions pv) x`).Scan(&data))
		return data
	}
	before := snapshot()
	sql, err := os.ReadFile(filepath.Join("..", "..", "..", "migrations", "000007_delivery.up.sql"))
	checkFile(t, err)
	for i, stmt := range []string{"", "UPDATE data_access SET runtime_key='old'", "UPDATE data_access SET state='GRANTED',container_id=repeat('a',64)"} {
		if stmt != "" {
			f.exec(t, stmt)
		}
		conn, e := db.Acquire(ctx)
		checkFile(t, e)
		_, e = conn.Exec(ctx, string(sql))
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
	f.exec(t, string(sql))
	if snapshot() != before {
		t.Fatal("changed historical assets")
	}
	f.assertDB(t, `SELECT count(*)=1 AND bool_and(closed_at IS NOT NULL) FROM data_access JOIN access_entries ON access_id=id`)
	f.assertDB(t, `SELECT to_regclass('occupied_assets') IS NULL AND to_regclass('access_events') IS NULL AND to_regprocedure('record_access_event()') IS NULL`)
}
