package platform_test

import (
	"encoding/json"
	"strings"
	"testing"
)

const managedBody = `{"type":"MANAGED","name":"  水文  ","tags":["rain"]}`
const externalBody = `{"type":"EXTERNAL","name":"门户","provider":"P","external_model_id":"M","source_url":"https://example.invalid/model"}`

func modelRef(id string) string { return `{"model_version_id":"` + id + `"}` }

func modelFile(id, path string) string { return `{"file_id":"` + id + `","path":"` + path + `"}` }

func labelBody(label string) string { return `{"label":"` + label + `"}` }

func modelID(t *testing.T, r response) string {
	t.Helper()
	var obj struct{ ID string }
	checkFile(t, json.Unmarshal(r.body, &obj))
	if obj.ID == "" {
		t.Fatal(string(r.body))
	}
	return obj.ID
}

func (f *fileFixture) model(t *testing.T, body string) string {
	t.Helper()
	return "/models/" + modelID(t, f.api(t, "POST", "/models", body, 201))
}

func (f *fileFixture) version(t *testing.T, m, label string) string {
	t.Helper()
	return modelID(t, f.api(t, "POST", m+"/versions", labelBody(label), 201))
}

func (f *fileFixture) published(t *testing.T, m, label string) string {
	t.Helper()
	id := f.version(t, m, label)
	f.api(t, "POST", m+"/versions/"+id+"/files", modelFile(f.upload(t, "a"), "a"), 201)
	f.api(t, "POST", m+"/versions/"+id+"/publish", "", 200)
	return id
}

func (f *fileFixture) modelPage(t *testing.T, path string, total int, ids ...string) {
	t.Helper()
	r := f.api(t, "GET", path, "", 200)
	var page struct {
		Total int
		Items []struct{ ID string }
	}
	checkFile(t, json.Unmarshal(r.body, &page))
	if page.Total != total || page.Items == nil || len(page.Items) != len(ids) {
		t.Fatal(string(r.body))
	}
	for i, id := range ids {
		if page.Items[i].ID != id {
			t.Fatal(string(r.body))
		}
	}
}

// TestModelLifecycle 验证清单、版本冻结、项目固定引用和删除保护。
func TestModelLifecycle(t *testing.T) {
	f := filesApp(t, nil)
	a, b := f.upload(t, "abc"), f.upload(t, "def")
	m := f.model(t, managedBody)
	mid := strings.TrimPrefix(m, "/models/")
	f.modelPage(t, "/models?q=Rain", 1, mid)
	f.modelPage(t, "/models?q=xyz", 0)
	f.modelPage(t, "/models?offset=1", 1)
	f.api(t, "PATCH", m, `{"name":"新","description":"说明","category":"hydro","tags":[]}`, 200)
	f.modelPage(t, "/models?q=hydro", 1, mid)
	f.api(t, "PATCH", m, `{"type":"EXTERNAL"}`, 400)
	f.api(t, "PATCH", m, `{"source_url":"https://example.com"}`, 400)
	f.api(t, "POST", m+"/versions", `{"label":"x","external_version_id":"x"}`, 400)
	id := f.version(t, m, "初稿")
	v := m + "/versions/" + id
	f.api(t, "POST", v+"/publish", "", 409)
	p, q := f.projectPath(t, "gee"), f.projectPath(t, "harness")
	refs := p + "/model-versions"
	f.api(t, "POST", refs, modelRef(id), 409)
	label := strings.Repeat("版", 64)
	f.api(t, "PATCH", v, labelBody(label), 200)
	expectProjectError(t, f.api(t, "POST", m+"/versions", labelBody(label), 409), "model_version_label_conflict")
	files := v + "/files"
	link := files + "/" + modelID(t, f.api(t, "POST", files, modelFile(a, "src/a"), 201))
	f.api(t, "DELETE", "/files/"+a, "", 409)
	for _, path := range []string{"src", "src/a", "src/a/b"} {
		f.api(t, "POST", files, modelFile(b, path), 409)
	}
	temp := modelID(t, f.api(t, "POST", files, modelFile(b, "src/ab"), 201))
	f.api(t, "PUT", link, modelFile(b, "src"), 409)
	f.api(t, "DELETE", files+"/"+temp, "", 204)
	f.api(t, "PUT", link, modelFile(b, "main"), 200)
	f.api(t, "DELETE", "/files/"+a, "", 204)
	f.modelPage(t, files, 1, strings.TrimPrefix(link, files+"/"))
	f.api(t, "POST", v+"/publish", "", 200)
	f.api(t, "POST", v+"/publish", "", 409)
	f.api(t, "PATCH", v, labelBody("other"), 409)
	f.api(t, "POST", files, modelFile(b, "x"), 409)
	f.api(t, "PUT", link, modelFile(b, "x"), 409)
	f.api(t, "DELETE", link, "", 409)
	f.api(t, "POST", refs, modelRef(id), 204)
	f.api(t, "POST", refs, modelRef(id), 204)
	f.api(t, "POST", q+"/model-versions", modelRef(id), 204)
	second := f.version(t, m, "v2")
	v2 := m + "/versions/" + second
	f.api(t, "POST", v2+"/files", modelFile(b, "b"), 201)
	f.api(t, "POST", v2+"/publish", "", 200)
	f.modelPage(t, m+"/versions?limit=1", 2, second)
	f.modelPage(t, refs, 1, id)
	f.api(t, "POST", refs, modelRef(second), 204)
	f.modelPage(t, refs, 2, second, id)
	f.assertQuota(t, p+datasets, 0)
	f.usage(t, 3, 0)
	f.api(t, "DELETE", refs+"/"+second, "", 204)
	f.api(t, "DELETE", refs+"/"+second, "", 204)
	f.api(t, "DELETE", v, "", 409)
	f.api(t, "DELETE", m, "", 409)
	f.assertDB(t, "SELECT count(*)=2 AND (SELECT count(*) FROM model_version_files)=2 FROM model_versions WHERE deleted_at IS NULL")
	f.api(t, "DELETE", v2, "", 204)
	f.api(t, "DELETE", refs+"/"+second, "", 404)
	f.api(t, "POST", m+"/versions", labelBody("v2"), 409)
	expectProjectError(t, f.api(t, "DELETE", "/files/"+b, "", 409), "file_referenced")
	f.api(t, "DELETE", p, "", 204)
	f.api(t, "DELETE", m, "", 409)
	f.api(t, "DELETE", q, "", 204)
	f.api(t, "GET", v, "", 200)
	f.api(t, "DELETE", m, "", 204)
	f.api(t, "GET", m, "", 404)
	f.api(t, "GET", v, "", 404)
	f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM model_version_files) AND NOT EXISTS(SELECT FROM model_versions WHERE deleted_at IS NULL)")
	f.api(t, "DELETE", "/files/"+b, "", 204)
}

// 直接加载旧版已发布登记，不经本地写接口创建。
func (f *fileFixture) legacyVersion(t *testing.T) (string, string) {
	t.Helper()
	var m, v string
	checkFile(t, f.db.QueryRow(t.Context(), `WITH old AS (
 INSERT INTO models(owner_id,type,name,provider,external_model_id,source_url)
 VALUES($1::text::uuid,'EXTERNAL','门户','P','M','https://example.invalid/model') RETURNING id)
 INSERT INTO model_versions(model_id,label,status,published_at,external_version_id)
 SELECT id,'legacy','PUBLISHED',now(),'remote' FROM old RETURNING model_id::text,id::text`, f.owner).Scan(&m, &v))
	return "/models/" + m, v
}

// TestModelExternal 验证旧登记、版本、文件和引用保留，禁止新增及维护。
func TestModelExternal(t *testing.T) {
	f := filesApp(t, nil)
	m, id := f.legacyVersion(t)
	file := f.upload(t, "abc")
	p := f.projectPath(t, "gee")
	refs := p + "/model-versions"
	f.exec(t, "INSERT INTO project_model_versions(project_id,model_version_id) VALUES($1::text::uuid,$2::text::uuid)", strings.TrimPrefix(p, "/projects/"), id)
	var draft, link string
	checkFile(t, f.db.QueryRow(t.Context(), "INSERT INTO model_versions(model_id,label) VALUES($1::text::uuid,'draft') RETURNING id::text", strings.TrimPrefix(m, "/models/")).Scan(&draft))
	checkFile(t, f.db.QueryRow(t.Context(), "INSERT INTO model_version_files(model_version_id,file_id,path) VALUES($1::text::uuid,$2::text::uuid,'old') RETURNING id::text", draft, file).Scan(&link))
	v := m + "/versions/" + draft
	f.api(t, "POST", "/models", externalBody, 400)
	other := *f
	other.client = browser(t)
	other.owner, other.headers = loginProjectUser(t, f.app, other.client, "project-user-b")
	other.api(t, "GET", m, "", 404)
	other.api(t, "DELETE", refs+"/"+id, "", 404)
	other.api(t, "GET", v+"/files", "", 404)
	for _, c := range []dataCall{{"PATCH", m, `{"name":"new"}`}, {"DELETE", m, ""}, {"POST", m + "/versions", labelBody("z")}, {"PATCH", v, labelBody("new")}, {"DELETE", v, ""}, {"POST", v + "/publish", ""}, {"POST", v + "/files", modelFile(file, "b")}, {"PUT", v + "/files/" + link, modelFile(file, "b")}, {"DELETE", v + "/files/" + link, ""}} {
		f.api(t, c.method, c.path, c.body, 409)
	}
	f.modelPage(t, refs, 1, id)
	f.api(t, "POST", refs, modelRef(id), 204)
	f.modelPage(t, v+"/files", 1, link)
	f.api(t, "DELETE", "/files/"+file, "", 409)
	for range 2 {
		f.api(t, "DELETE", refs+"/"+id, "", 204)
	}
	f.api(t, "POST", refs, modelRef(id), 409)
	f.modelPage(t, refs, 0)
	if !strings.Contains(string(f.api(t, "GET", m, "", 200).body), `"provider":"P"`) || !strings.Contains(string(f.api(t, "GET", m+"/versions/"+id, "", 200).body), `"external_version_id":"remote"`) {
		t.Fatal("legacy data changed")
	}
	f.assertDB(t, "SELECT count(*)=2 AND bool_and(deleted_at IS NULL) FROM model_versions")
	f.api(t, "DELETE", "/files/"+file, "", 409)
}

// TestModelIsolation 验证写保护、所有权、非就绪文件和发布时复核。
func TestModelIsolation(t *testing.T) {
	f := filesApp(t, nil)
	base := f.app.server.URL + "/api/v1/models"
	sendProject(t, browser(t), "GET", base, nil, "", 401)
	sendProject(t, f.client, "POST", base, nil, managedBody, 403)
	m := f.model(t, managedBody)
	id := f.published(t, m, "v")
	v := m + "/versions/" + id
	other := *f
	other.client = browser(t)
	other.owner, other.headers = loginProjectUser(t, f.app, other.client, "project-user-b")
	other.modelPage(t, "/models", 0)
	own := other.model(t, managedBody)
	if own == m {
		t.Fatal("shared identity")
	}
	for _, path := range []string{m, v} {
		other.api(t, "GET", path, "", 404)
		other.api(t, "PATCH", path, `{"description":"x"}`, 404)
		other.api(t, "DELETE", path, "", 404)
	}
	other.api(t, "POST", v+"/publish", "", 404)
	other.api(t, "POST", m+"/versions", labelBody("x"), 404)
	other.api(t, "GET", own+"/versions/"+id, "", 404)
	other.api(t, "POST", other.projectPath(t, "gee")+"/model-versions", modelRef(id), 404)
	other.api(t, "POST", f.projectPath(t, "gee")+"/model-versions", modelRef(id), 404)
	draft := m + "/versions/" + f.version(t, m, "x")
	files := draft + "/files"
	f.api(t, "POST", files, modelFile(other.upload(t, "b"), "x"), 404)
	a := f.upload(t, "a")
	f.api(t, "POST", files, modelFile(a, "x"), 201)
	f.exec(t, "UPDATE files SET status='DELETING' WHERE id::text=$1", a)
	f.api(t, "POST", files, modelFile(a, "y"), 404)
	f.api(t, "POST", draft+"/publish", "", 404)
	f.assertDB(t, "SELECT status='DRAFT' AND published_at IS NULL FROM model_versions WHERE label='x'")
	f.exec(t, "UPDATE files SET status='READY' WHERE id::text=$1", a)
}

// TestModelRollback 在解除关联后注入异常，检查整个事务和文件保护。
func TestModelRollback(t *testing.T) {
	f := filesApp(t, nil)
	m := f.model(t, managedBody)
	a := f.upload(t, "a")
	id := f.version(t, m, "v")
	v := m + "/versions/" + id
	f.api(t, "POST", v+"/files", modelFile(a, "a"), 201)
	f.api(t, "POST", v+"/publish", "", 200)
	p := f.projectPath(t, "gee")
	refs := p + "/model-versions"
	f.api(t, "POST", refs, modelRef(id), 204)
	f.exec(t, `CREATE FUNCTION reject_change() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'injected'; END $$`)
	f.exec(t, "CREATE TRIGGER fault AFTER DELETE ON project_model_versions FOR EACH ROW EXECUTE FUNCTION reject_change()")
	f.api(t, "DELETE", p, "", 500)
	f.modelPage(t, refs, 1, id)
	f.exec(t, "DROP TRIGGER fault ON project_model_versions")
	f.api(t, "DELETE", p, "", 204)
	f.exec(t, "CREATE TRIGGER fault AFTER UPDATE ON models FOR EACH ROW EXECUTE FUNCTION reject_change()")
	f.api(t, "DELETE", m, "", 500)
	f.api(t, "GET", v, "", 200)
	f.api(t, "DELETE", "/files/"+a, "", 409)
	f.exec(t, "ALTER TABLE model_version_files RENAME TO missing_links")
	sendProject(t, f.client, "GET", f.app.server.URL+"/readyz", nil, "", 503)
	f.send(t, "DELETE", "/"+a, "", 503)
	f.exec(t, "ALTER TABLE missing_links RENAME TO model_version_files")
	sendProject(t, f.client, "GET", f.app.server.URL+"/readyz", nil, "", 200)
	f.api(t, "GET", "/files/"+a, "", 200)
}

// TestModelSourceSize 验证旧来源长度边界也不能绕过写入限制。
func TestModelSourceSize(t *testing.T) {
	f := filesApp(t, nil)
	var text strings.Builder
	for i := range 640 {
		text.WriteRune(rune(0x20000 + i))
	}
	chars := []rune(text.String())
	body := func(n int) string {
		return `{"type":"EXTERNAL","name":"x","provider":"` + string(chars[:n]) + `","external_model_id":"` + string(chars[128:]) + `"}`
	}
	f.api(t, "POST", "/models", body(129), 400)
	f.api(t, "POST", "/models", body(128), 400)
	f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM models)")
}
