package platform_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"uuid"
)

const datasets = "/datasets"

func (f *fileFixture) api(t *testing.T, method, path, body string, status int) response {
	t.Helper()
	return sendProject(t, f.client, method, f.app.server.URL+"/api/v1"+path, f.headers, body, status)
}

func fileIDs(ids ...string) string {
	b, _ := json.Marshal(ids)
	return `{"file_ids":` + string(b) + `}`
}

func createData(ids ...string) string { return `{"name":"  观测  ",` + fileIDs(ids...)[1:] }

func ref(id string) string { return `{"dataset_id":"` + id + `"}` }

func (f *fileFixture) upload(t *testing.T, body string) string {
	t.Helper()
	return meta(t, f.post(t, "a.dat", body, "", fmt.Sprint(len(body)), 201)).ID
}

func (f *fileFixture) dataset(t *testing.T, ids ...string) string {
	t.Helper()
	r := f.api(t, "POST", datasets, createData(ids...), 201)
	var d struct {
		ID, Name string
		Count    int `json:"file_count"`
		Tags     []string
	}
	checkFile(t, json.Unmarshal(r.body, &d))
	if d.ID == "" || d.Count != len(ids) || d.Name != "观测" || d.Tags == nil {
		t.Fatal(string(r.body))
	}
	return d.ID
}

func (f *fileFixture) projectPath(t *testing.T, kind string) string {
	t.Helper()
	return "/projects/" + readProject(t, f.api(t, "POST", "/projects", `{"name":"p","type":"`+kind+`"}`, 201)).ID
}

func (f *fileFixture) assertDB(t *testing.T, sql string, args ...any) {
	t.Helper()
	var ok bool
	checkFile(t, f.db.QueryRow(t.Context(), sql, args...).Scan(&ok))
	if !ok {
		t.Fatalf("database assertion failed: %s", sql)
	}
}

func (f *fileFixture) assertQuota(t *testing.T, path string, used int64) {
	t.Helper()
	r := f.api(t, "GET", path+"/quota", "", 200)
	var q map[string]int64
	checkFile(t, json.Unmarshal(r.body, &q))
	if n, ok := q["used_bytes"]; !ok || len(q) != 1 || n != used {
		t.Fatalf("got %s want used_bytes=%d", r.body, used)
	}
}

// TestDataLifecycle 验证多对多关联、动态组成、容量、软删除与文件保护。
func TestDataLifecycle(t *testing.T) {
	f := filesApp(t, nil)
	a, b, c, d := f.upload(t, "ab"), f.upload(t, "ab"), f.upload(t, "cd"), f.upload(t, "e")
	f.api(t, "POST", datasets, `{"name":"x","file_ids":[]}`, 400)
	f.api(t, "POST", datasets, createData(a, a), 400)
	f.api(t, "POST", datasets, createData(a, uuid.NewV4().String()), 404)
	f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM datasets) AND NOT EXISTS(SELECT FROM dataset_files)")
	x := f.dataset(t, a)
	item := datasets + "/" + x
	files := item + "/files"
	expectProjectError(t, f.api(t, "DELETE", files+"/"+a, "", 409), "dataset_last_file")
	f.api(t, "POST", files, fileIDs(b, c), 204)
	f.api(t, "DELETE", files+"/"+c, "", 204)
	f.api(t, "POST", files, fileIDs(b, d), 409)
	f.api(t, "POST", files, fileIDs(d, uuid.NewV4().String()), 404)
	f.assertDB(t, "SELECT count(*)=2 FROM dataset_files")
	f.api(t, "PUT", files, fileIDs(c), 204)
	f.api(t, "PUT", files, fileIDs(a, b), 204)
	y, z := f.dataset(t, b, c), f.dataset(t, d)
	for _, path := range []string{datasets + "?limit=1&offset=1", files + "?limit=1"} {
		var page struct {
			Total int
			Items []struct{ ID string }
		}
		r := f.api(t, "GET", path, "", 200)
		checkFile(t, json.Unmarshal(r.body, &page))
		if len(page.Items) != 1 || page.Items[0].ID == "" || page.Total < 2 || strings.Contains(string(r.body), "storage") {
			t.Fatal(string(r.body))
		}
	}
	p, q := f.projectPath(t, "harness"), f.projectPath(t, "gee")
	refs := p + datasets
	f.api(t, "POST", refs, ref(x), 204)
	f.api(t, "POST", refs, ref(x), 204)
	f.api(t, "POST", refs, ref(y), 204)
	f.api(t, "POST", q+datasets, ref(x), 204)
	f.assertQuota(t, refs, 6)
	f.assertQuota(t, q+datasets, 4)
	f.api(t, "POST", refs, ref(z), 204)
	f.assertQuota(t, refs, 7)
	f.api(t, "DELETE", refs+"/"+z, "", 204)
	if !strings.Contains(string(f.api(t, "GET", refs, "", 200).body), `"total":2`) {
		t.Fatal("incorrect project list")
	}
	f.api(t, "POST", files, fileIDs(c), 204)
	f.assertQuota(t, q+datasets, 6)
	f.api(t, "DELETE", files+"/"+b, "", 204)
	f.assertQuota(t, q+datasets, 4)
	f.api(t, "PUT", files, fileIDs(a, b), 204)
	f.api(t, "DELETE", item, "", 409)
	patch := `{"name":"new","category":"C","description":"D","tags":["T"],"source":"S","source_url":"https://example.invalid/data","license":"L"}`
	f.api(t, "PATCH", item, patch, 200)
	detail := string(f.api(t, "GET", item, "", 200).body)
	for _, field := range strings.Split(strings.Trim(patch, "{}")+`,"size_bytes":4`, ",") {
		if !strings.Contains(detail, field) {
			t.Fatal(detail, field)
		}
	}
	f.api(t, "PATCH", item, `{"tags":[]}`, 200)
	f.api(t, "DELETE", refs+"/"+x, "", 204)
	f.api(t, "DELETE", refs+"/"+x, "", 204)
	f.assertQuota(t, refs, 4)
	f.api(t, "PUT", files, fileIDs(c), 204)
	f.assertQuota(t, q+datasets, 2)
	f.api(t, "DELETE", q, "", 204)
	f.api(t, "POST", q+datasets, ref(x), 404)
	f.api(t, "PUT", files, fileIDs(b, a), 204)
	expectProjectError(t, f.send(t, "DELETE", "/"+b, "", 409), "file_referenced")
	f.api(t, "DELETE", item, "", 204)
	f.api(t, "GET", item, "", 404)
	f.api(t, "PATCH", item, patch, 404)
	f.api(t, "POST", refs, ref(x), 404)
	f.api(t, "DELETE", refs+"/"+x, "", 404)
	f.assertDB(t, `SELECT deleted_at IS NOT NULL AND name='new' AND cardinality(tags)=0 AND NOT EXISTS(SELECT FROM dataset_files WHERE dataset_id=d.id) FROM datasets d WHERE id::text=$1`, x)
	f.api(t, "POST", refs, ref(z), 204)
	f.api(t, "DELETE", p, "", 204)
	f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM project_datasets)")
	f.api(t, "GET", datasets+"/"+y, "", 200)
	f.send(t, "DELETE", "/"+b, "", 409)
	meta(t, f.send(t, "GET", "/"+b, "", 200))
	if string(f.send(t, "GET", "/"+b+"/content", "", 200).body) != "ab" {
		t.Fatal("protected file lost")
	}
	f.api(t, "DELETE", datasets+"/"+y, "", 204)
	f.usage(t, 7, 0)
	f.send(t, "DELETE", "/"+b, "", 204)
	f.usage(t, 5, 0)
}

// TestDataIsolation 验证无会话、写保护、私有资源隔离及非就绪状态。
func TestDataIsolation(t *testing.T) {
	f := filesApp(t, nil)
	a := f.upload(t, "x")
	x := f.dataset(t, a)
	p := f.projectPath(t, "gee")
	base := f.app.server.URL + "/api/v1"
	sendProject(t, browser(t), "GET", base+datasets, nil, "", 401)
	for _, key := range []string{"Origin", "X-CSRF-Token", ""} {
		h := f.headers.Clone()
		if key == "" {
			delete(h, csrfHeader)
		} else {
			h[key] = []string{"invalid"}
		}
		sendProject(t, f.client, "PUT", base+datasets+"/"+x+"/files", h, fileIDs(a), 403)
	}
	other := *f
	other.client = browser(t)
	other.owner, other.headers = loginProjectUser(t, f.app, other.client, "project-user-b")
	b := other.upload(t, "b")
	y := other.dataset(t, b)
	q := other.projectPath(t, "gee")
	for _, id := range []string{y, uuid.NewV4().String()} {
		expectProjectError(t, f.api(t, "GET", datasets+"/"+id, "", 404), "dataset_not_found")
		expectProjectError(t, f.api(t, "POST", p+datasets, ref(id), 404), "dataset_not_found")
		f.api(t, "DELETE", datasets+"/"+id, "", 404)
		f.api(t, "DELETE", p+datasets+"/"+id, "", 404)
	}
	f.api(t, "POST", q+datasets, ref(x), 404)
	f.api(t, "GET", q+datasets+"/quota", "", 404)
	expectProjectError(t, f.api(t, "POST", datasets, createData(a, b), 404), "file_not_found")
	f.api(t, "POST", datasets+"/"+x+"/files", fileIDs(b), 404)
	for _, state := range []string{"UPLOADING", "FAILED", "DELETING", "DELETED"} {
		id := uuid.NewV4().String()
		f.exec(t, `INSERT INTO files(id,owner_id,storage_key,original_name,name,media_type,status,reserved_bytes,size_bytes,sha256,deleted_at)
 SELECT $1::text::uuid,$2::text::uuid,gen_random_uuid(),'x','x','x',$3,0,
 CASE WHEN $3 IN ('DELETING','DELETED') THEN 1 END,CASE WHEN $3 IN ('DELETING','DELETED') THEN repeat('a',64) END,
 CASE WHEN $3='DELETED' THEN now() END`, id, f.owner, state)
		expectProjectError(t, f.api(t, "POST", datasets, createData(a, id), 404), "file_not_found")
	}
	f.assertDB(t, "SELECT (SELECT count(*) FROM datasets)=2 AND (SELECT count(*) FROM dataset_files)=2")
}

// TestDataLowerLimits 在同一数据库上重新加载更低的配置，验证存量访问和新增准入。
func TestDataLowerLimits(t *testing.T) {
	f := filesApp(t, nil)
	a, b, c := f.upload(t, "aa"), f.upload(t, "b"), f.upload(t, "c")
	x, y, z, w := f.dataset(t, a, b), f.dataset(t, a), f.dataset(t, c), f.dataset(t, a, b)
	p := f.projectPath(t, "gee") + datasets
	f.api(t, "POST", p, ref(x), 204)
	t.Setenv("DATA_MAX_DATASETS_PER_USER", "3")
	t.Setenv("DATA_MAX_FILES_PER_DATASET", "1")
	t.Setenv("DATA_MAX_DATASETS_PER_PROJECT", "2")
	f.reloadData(t)
	f.assertQuota(t, p, 3)
	f.api(t, "GET", datasets+"/"+x, "", 200)
	f.api(t, "GET", p, "", 200)
	f.api(t, "POST", p, ref(z), 204)
	f.assertQuota(t, p, 4)
	f.api(t, "DELETE", p+"/"+z, "", 204)
	f.api(t, "POST", p, ref(y), 204)
	f.api(t, "POST", p, ref(x), 204)
	expectProjectError(t, f.api(t, "POST", p, ref(w), 409), "project_dataset_limit_exceeded")
	t.Setenv("DATA_MAX_DATASETS_PER_PROJECT", "1")
	f.reloadData(t)
	f.assertQuota(t, p, 3)
	expectProjectError(t, f.api(t, "POST", p, ref(w), 409), "project_dataset_limit_exceeded")
	f.api(t, "DELETE", p+"/"+x, "", 204)
	f.assertQuota(t, p, 2)
	files := datasets + "/" + x + "/files"
	expectProjectError(t, f.api(t, "POST", files, fileIDs(c), 409), "dataset_file_limit_exceeded")
	f.api(t, "DELETE", files+"/"+b, "", 204)
	f.api(t, "POST", files, fileIDs(b), 409)
	expectProjectError(t, f.api(t, "POST", datasets, createData(c), 409), "dataset_limit_exceeded")
	f.api(t, "DELETE", datasets+"/"+w, "", 204)
	expectProjectError(t, f.api(t, "POST", datasets, createData(c), 409), "dataset_limit_exceeded")
	f.api(t, "DELETE", datasets+"/"+z, "", 204)
	f.api(t, "POST", datasets, createData(a, b), 409)
	f.dataset(t, c)
	f.api(t, "DELETE", p+"/"+y, "", 204)
	f.assertQuota(t, p, 0)
}

// TestDataRollback 在多步骤写入中触发真实数据库错误，验证整个事务撤销。
func TestDataRollback(t *testing.T) {
	f := filesApp(t, nil)
	a, b, c := f.upload(t, "a"), f.upload(t, "b"), f.upload(t, "c")
	x := f.dataset(t, a)
	item := datasets + "/" + x
	p := f.projectPath(t, "gee")
	f.exec(t, `CREATE FUNCTION reject_change() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'injected'; END $$`)
	f.exec(t, `CREATE TRIGGER fault AFTER INSERT ON dataset_files FOR EACH ROW EXECUTE FUNCTION reject_change()`)
	f.api(t, "POST", datasets, createData(b, c), 500)
	for _, method := range []string{"POST", "PUT"} {
		f.api(t, method, item+"/files", fileIDs(b, c), 500)
	}
	f.assertDB(t, `SELECT (SELECT count(*) FROM datasets)=1 AND count(*)=1 AND bool_and(file_id::text=$1) FROM dataset_files`, a)
	f.exec(t, "DROP TRIGGER fault ON dataset_files")
	f.exec(t, "CREATE TRIGGER fault AFTER INSERT ON project_datasets FOR EACH ROW EXECUTE FUNCTION reject_change()")
	f.api(t, "POST", p+datasets, ref(x), 500)
	f.assertQuota(t, p+datasets, 0)
	f.exec(t, "DROP TRIGGER fault ON project_datasets")
	f.api(t, "POST", p+datasets, ref(x), 204)
	f.exec(t, "CREATE TRIGGER fault AFTER DELETE ON project_datasets FOR EACH ROW EXECUTE FUNCTION reject_change()")
	f.api(t, "DELETE", p, "", 500)
	f.assertQuota(t, p+datasets, 1)
	f.exec(t, "DROP TRIGGER fault ON project_datasets")
	f.api(t, "DELETE", p, "", 204)
	f.exec(t, "CREATE TRIGGER fault AFTER DELETE ON dataset_files FOR EACH ROW EXECUTE FUNCTION reject_change()")
	f.api(t, "DELETE", item, "", 500)
	f.api(t, "GET", item, "", 200)
	f.send(t, "DELETE", "/"+a, "", 409)
	f.exec(t, "CREATE TRIGGER fault AFTER UPDATE ON files FOR EACH ROW EXECUTE FUNCTION reject_change()")
	f.send(t, "DELETE", "/"+b, "", 503)
	meta(t, f.send(t, "GET", "/"+b, "", 200))
	if string(f.send(t, "GET", "/"+b+"/content", "", 200).body) != "b" {
		t.Fatal("delete reached storage")
	}
	f.usage(t, 3, 0)
}

// TestDataPage 验证时间相同时的分页顺序、空页及项目关联过滤。
func TestDataPage(t *testing.T) {
	f := filesApp(t, nil)
	a, b := f.upload(t, "a"), f.upload(t, "b")
	x, y := f.dataset(t, a, b), f.dataset(t, b)
	p := f.projectPath(t, "harness") + datasets
	f.api(t, "POST", p, ref(x), 204)
	f.exec(t, "UPDATE datasets SET updated_at=now()")
	for _, tc := range []struct {
		path  string
		total int
		want  string
	}{
		{datasets + "?limit=1", 2, max(x, y)},
		{datasets + "?limit=1&offset=1", 2, min(x, y)},
		{datasets + "?limit=1&offset=2", 2, ""},
		{p, 1, x},
		{datasets + "/" + x + "/files?limit=1", 2, min(a, b)},
	} {
		var page struct {
			Total int
			Items []struct{ ID string }
		}
		r := f.api(t, "GET", tc.path, "", 200)
		checkFile(t, json.Unmarshal(r.body, &page))
		if page.Total != tc.total || page.Items == nil || tc.want == "" && len(page.Items) != 0 || tc.want != "" && (len(page.Items) != 1 || page.Items[0].ID != tc.want) {
			t.Fatalf("%s returned %s", tc.path, r.body)
		}
	}
}

// TestDataReadiness 验证缺失关联表时就绪检查和删除准入均安全失败。
func TestDataReadiness(t *testing.T) {
	f := filesApp(t, nil)
	a := f.upload(t, "a")
	f.dataset(t, a)
	f.exec(t, "ALTER TABLE dataset_files RENAME TO missing_links")
	sendProject(t, f.client, "GET", f.app.server.URL+"/readyz", nil, "", 503)
	f.send(t, "DELETE", "/"+a, "", 503)
	meta(t, f.send(t, "GET", "/"+a, "", 200))
	if string(f.send(t, "GET", "/"+a+"/content", "", 200).body) != "a" {
		t.Fatal("file lost")
	}
	f.exec(t, "ALTER TABLE missing_links RENAME TO dataset_files")
	sendProject(t, f.client, "GET", f.app.server.URL+"/readyz", nil, "", 200)
}
