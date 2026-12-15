// Package model_test 验证模型请求与配置的边界。
package model_test

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/model"
)

// TestModelValidation 验证不合法请求在访问数据库之前被拒绝。
func TestModelValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	model.Register(router.Group(""), nil, config.Model{}, func(*gin.Context) string { return "owner" }, nil)
	const id = "9cb9100c-f6cf-43de-838a-66b592a53afb"
	const item = "/models/" + id
	const versions = item + "/versions"
	const v = versions + "/" + id
	reject := func(method, path, body string) {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != 400 {
			t.Errorf("%s %s %.80s: %d", method, path, body, w.Code)
		}
	}
	for _, path := range []string{"", " ", ".", "..", "a/../b", "%2e%2e/a", "a\u200bb", "./a", "/a", "a/", "a//b", "a/./b", "a/ b", "a /b", "a.//b", "a.", "a\\b", "C:/x", "x:y", "a\u0000b", "a\nb", "a\u007fb", strings.Repeat("数", 342)} {
		body, _ := json.Marshal(map[string]string{"file_id": id, "path": path})
		reject("POST", v+"/files", string(body))
	}
	for _, path := range []string{"/models/x", "/models?limit=0", "/models?offset=-1", "/models?limit=101", "/models?q=a&q=b", "/models?q=%FF", "/models?owner_id=x", versions + "?q=x", v + "?limit=3"} {
		reject("GET", path, "")
	}
	for _, body := range []string{`{}`, `{"type":"MANAGED","name":" "}`, `{"type":"EXTERNAL","name":"x","provider":"p"}`, `{"type":"EXTERNAL","name":"x","provider":" ","external_model_id":"i"}`, `{"type":"MANAGED","name":"x","provider":"p"}`, `{"type":"SCRIPT","name":"x"}`} {
		reject("POST", "/models", body)
	}
	for _, body := range []string{`{"Name":"a"}`, `{"name":null}`, `{"name":"x","name":"y"}`, `{"name":"x"}{}`, `{"tags":[null]}`, `{"tags":[""]}`, `{"tags":null}`, `{"source_url":"file:///tmp"}`, `{"source_url":"https://user@example.com"}`, `{"name":"` + strings.Repeat("字", 129) + `"}`, strings.Repeat(" ", 256<<10) + `{"name":"a"}`} {
		reject("PATCH", item, body)
	}
	for _, key := range []string{"owner_id", "id", "type", "provider", "external_model_id"} {
		reject("PATCH", item, `{"`+key+`":"x"}`)
	}
	for _, body := range []string{`{"status":"DRAFT"}`, `{"model_id":"x"}`, `{"label":" "}`, `{"label":"` + strings.Repeat("字", 65) + `"}`} {
		reject("PATCH", v, body)
	}
	reject("POST", v+"/publish", "{}")
	reject("POST", versions, `{"description":"x"}`)
	reject("POST", v+"/files", `{"file_id":"bad","path":"a"}`)
	reject("POST", "/projects/"+id+"/model-versions", `{"model_version_id":"bad"}`)
}

// TestModelConfig 验证默认值与四项正整数限制。
func TestModelConfig(t *testing.T) {
	keys := []string{"MODEL_MAX_MODELS_PER_USER", "MODEL_MAX_VERSIONS_PER_MODEL", "MODEL_MAX_FILES_PER_VERSION", "MODEL_MAX_VERSIONS_PER_PROJECT"}
	for _, k := range keys {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	m, err := config.LoadModel()
	if err != nil || m != (config.Model{ModelsPerUser: 1000, VersionsPerModel: 100, FilesPerVersion: 1000, VersionsPerProject: 100}) {
		t.Fatalf("%+v %v", m, err)
	}
	for _, k := range keys {
		for _, v := range []string{"", "0", "-1", "1.5", "9223372036854775808"} {
			t.Setenv(k, v)
			if _, err := config.LoadModel(); err == nil {
				t.Errorf("accepted %s=%s", k, v)
			}
		}
		t.Setenv(k, "1")
	}
}
