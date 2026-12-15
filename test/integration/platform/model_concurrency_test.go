package platform_test

import (
	"strings"
	"testing"
)

// TestModelConcurrency 在两个真实请求都进入行锁等待链后释放锁，验证最终状态。
func TestModelConcurrency(t *testing.T) {
	created := [][2]int{{201, 409}, {409, 201}}
	attached := [][2]int{{204, 409}, {409, 204}}
	t.Run("models", func(t *testing.T) {
		t.Setenv("MODEL_MAX_MODELS_PER_USER", "1")
		f := filesApp(t, nil)
		c := dataCall{"POST", "/models", managedBody}
		f.compete(t, "users", f.owner, c, c, created...)
		f.assertDB(t, "SELECT count(*)=1 FROM models")
	})
	t.Run("external", func(t *testing.T) {
		t.Setenv("MODEL_MAX_MODELS_PER_USER", "1")
		f := filesApp(t, nil)
		c := dataCall{"POST", "/models", externalBody}
		f.compete(t, "users", f.owner, c, c, [2]int{201, 200}, [2]int{200, 201})
		f.assertDB(t, "SELECT count(*)=1 FROM models")
	})
	t.Run("versions", func(t *testing.T) {
		t.Setenv("MODEL_MAX_VERSIONS_PER_MODEL", "1")
		f := filesApp(t, nil)
		m := f.model(t, managedBody)
		f.compete(t, "models", strings.TrimPrefix(m, "/models/"), dataCall{"POST", m + "/versions", labelBody("x")}, dataCall{"POST", m + "/versions", labelBody("y")}, created...)
		f.assertDB(t, "SELECT count(*)=1 FROM model_versions")
	})
	t.Run("files", func(t *testing.T) {
		t.Setenv("MODEL_MAX_FILES_PER_VERSION", "1")
		f := filesApp(t, nil)
		m := f.model(t, managedBody)
		id := f.version(t, m, "x")
		path := m + "/versions/" + id + "/files"
		a := f.upload(t, "a")
		f.compete(t, "model_versions", id, dataCall{"POST", path, modelFile(a, "a")}, dataCall{"POST", path, modelFile(a, "b")}, created...)
		f.assertDB(t, "SELECT count(*)=1 FROM model_version_files")
	})
	t.Run("fileDelete", func(t *testing.T) {
		f := filesApp(t, nil)
		m := f.model(t, managedBody)
		path := m + "/versions/" + f.version(t, m, "x") + "/files"
		a := f.upload(t, "a")
		f.compete(t, "files", a, dataCall{"POST", path, modelFile(a, "a")}, dataCall{"DELETE", "/files/" + a, ""}, [2]int{201, 409}, [2]int{404, 204})
		f.assertDB(t, "SELECT (status='READY')=EXISTS(SELECT FROM model_version_files) FROM files")
	})
	t.Run("publish", func(t *testing.T) {
		f := filesApp(t, nil)
		m := f.model(t, managedBody)
		id := f.version(t, m, "x")
		v := m + "/versions/" + id
		link := modelID(t, f.api(t, "POST", v+"/files", modelFile(f.upload(t, "a"), "a"), 201))
		f.compete(t, "model_versions", id, dataCall{"DELETE", v + "/files/" + link, ""}, dataCall{"POST", v + "/publish", ""}, [2]int{204, 409}, [2]int{409, 200})
		f.assertDB(t, "SELECT (status='PUBLISHED')=EXISTS(SELECT FROM model_version_files) FROM model_versions")
	})
	t.Run("patch", func(t *testing.T) {
		f := filesApp(t, nil)
		m := f.model(t, externalBody)
		id := f.version(t, m, "x")
		v := m + "/versions/" + id
		f.compete(t, "model_versions", id, dataCall{"PATCH", v, labelBody("y")}, dataCall{"POST", v + "/publish", ""}, [2]int{200, 200}, [2]int{409, 200})
		f.assertDB(t, "SELECT status='PUBLISHED' AND published_at IS NOT NULL FROM model_versions")
		f.api(t, "PATCH", v, labelBody("z"), 409)
	})
	for _, target := range []string{"model", "version", "project", "quota", "duplicate"} {
		t.Run(target, func(t *testing.T) {
			t.Setenv("MODEL_MAX_VERSIONS_PER_PROJECT", "1")
			f := filesApp(t, nil)
			m := f.model(t, externalBody)
			id := f.published(t, m, "x")
			p := f.projectPath(t, "gee")
			pid := strings.TrimPrefix(p, "/projects/")
			add := dataCall{"POST", p + "/model-versions", modelRef(id)}
			switch target {
			case "model", "version":
				path := m
				if target == "version" {
					path += "/versions/" + id
				}
				f.compete(t, "models", strings.TrimPrefix(m, "/models/"), add, dataCall{"DELETE", path, ""}, [2]int{204, 409}, [2]int{404, 204})
				f.assertDB(t, "SELECT (deleted_at IS NULL)=EXISTS(SELECT FROM project_model_versions) FROM model_versions")
			case "project":
				f.compete(t, "projects", pid, add, dataCall{"DELETE", p, ""}, [2]int{204, 204}, [2]int{404, 204})
				f.assertDB(t, "SELECT deleted_at IS NOT NULL AND NOT EXISTS(SELECT FROM project_model_versions) FROM projects")
			case "quota":
				other := dataCall{"POST", add.path, modelRef(f.published(t, m, "y"))}
				f.compete(t, "projects", pid, add, other, attached...)
				f.assertDB(t, "SELECT count(*)=1 FROM project_model_versions")
			case "duplicate":
				f.compete(t, "projects", pid, add, add, [2]int{204, 204})
				f.assertDB(t, "SELECT count(*)=1 FROM project_model_versions")
			}
		})
	}
}
