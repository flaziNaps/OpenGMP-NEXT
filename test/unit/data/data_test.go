// Package data_test 验证数据接口的输入边界与配置。
package data_test

import (
	"math"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/data"
)

// TestDataValidation 验证非法输入在访问数据库之前被拒绝。
func TestDataValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	data.Register(router.Group(""), nil, config.Data{}, func(*gin.Context) string { return "owner" }, nil)
	const id = "9cb9100c-f6cf-43de-838a-66b592a53afb"
	const base = "/datasets"
	const item = base + "/" + id
	for _, tc := range []struct{ method, path, body string }{
		{"GET", base + "?limit=101", ""}, {"GET", base + "?limit=0", ""}, {"GET", base + "?offset=-1", ""}, {"GET", base + "?offset=1&offset=2", ""}, {"GET", item + "?x=1", ""},
		{"GET", base + "/bad", ""}, {"DELETE", item + "/files/no", ""}, {"POST", "/projects/" + id + "/datasets", `{"dataset_id":"bad"}`},
		{"POST", base, `{"name":"x","file_ids":[]}`}, {"POST", base, `{"name":"x","file_ids":["bad"]}`},
		{"POST", item + "/files", `{"file_ids":["` + id + `","` + strings.ToUpper(id) + `"]}`},
		{"PUT", item + "/files", `{"file_ids":[` + strings.Repeat(`"`+id+`",`, 4096) + `"` + id + `"]}`},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_dataset_parameters") {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
	for _, body := range []string{
		`{}`, `{"name":"  "}`, `{"name":"` + strings.Repeat("字", 129) + `"}`, `{"description":"` + strings.Repeat("x", 4097) + `"}`,
		`{"tags":[" "]}`, `{"tags":[null]}`, `{"tags":[` + strings.Repeat(`"x",`, 32) + `"x"]}`, `{"tags":["` + strings.Repeat("a", 65) + `"]}`,
		`{"source_url":"file:///etc"}`, `{"source_url":"https://"}`, `{"category":"` + strings.Repeat("x", 129) + `"}`,
		`{"file_ids":[]}`, `{"name":null}`, `{"tags":null}`, `{"name":"x","name":"y"}`, `{"name":"x"}{}`, `{"owner_id":"x"}`,
		`{"size_bytes":0}`, `{"status":"READY"}`, `{"file_count":1}`, `{"source":"\u0000"}`, strings.Repeat(" ", 256<<10) + `{}`,
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("PATCH", item, strings.NewReader(body)))
		if w.Code != 400 {
			t.Errorf("PATCH %.50s: %d", body, w.Code)
		}
	}
}

// TestDataConfig 验证默认值和所有限制的整数校验。
func TestDataConfig(t *testing.T) {
	keys := []string{"DATA_PROJECT_QUOTA_BYTES", "DATA_MAX_DATASETS_PER_USER", "DATA_MAX_FILES_PER_DATASET", "DATA_MAX_DATASETS_PER_PROJECT"}
	for _, key := range keys {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	got, err := config.LoadData()
	if err != nil || got != (config.Data{ProjectQuota: 5000000000, DatasetsPerUser: 1000, FilesPerDataset: 1000, DatasetsPerProject: 100}) {
		t.Fatal(got, err)
	}
	for _, key := range keys {
		for _, value := range []string{"", "0", "-1", "1.2", "9223372036854775808"} {
			t.Run(key+"="+value, func(t *testing.T) {
				t.Setenv(key, value)
				if _, err := config.LoadData(); err == nil || !strings.Contains(err.Error(), key) {
					t.Fatal(err)
				}
			})
		}
	}
}

// TestUsage 验证精确到字节的上限和降额后的零增量规则。
func TestUsage(t *testing.T) {
	if !data.AllowsUsage(2, 3, 3) || !data.AllowsUsage(math.MaxInt64, math.MaxInt64, 1) || data.AllowsUsage(3, 4, 2) || data.AllowsUsage(math.MaxInt64-1, math.MaxInt64, math.MaxInt64-1) {
		t.Fatal("incorrect quota admission")
	}
}
