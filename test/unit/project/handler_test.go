package project_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/project"
	"github.com/gin-gonic/gin"
)

// TestProjectRequestBodyLimits 确认请求体大小和编码错误在访问数据库前被识别。
func TestProjectRequestBodyLimits(t *testing.T) {
	const maxRequestBytes = 64 << 10
	const path = "/projects/de305d54-75b4-431b-adb2-eb6b9e546014"
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"exact byte limit", "{}" + strings.Repeat(" ", maxRequestBytes-2), project.ErrInvalidParameters},
		{"above byte limit", "{}" + strings.Repeat(" ", maxRequestBytes-1), project.ErrInvalidRequest},
		{"invalid UTF-8", "{\"name\":\"\xff\"}", project.ErrInvalidRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := gin.New()
			project.Register(router.Group("/projects"), nil, func(endpoint func(*gin.Context, string) error) gin.HandlerFunc {
				return func(c *gin.Context) {
					// 请求必须在访问数据库前被拒绝。空对象可用来区分解析与字段校验错误。
					if err := endpoint(c, ""); !errors.Is(err, tc.want) {
						t.Errorf("project endpoint returned %v, want %v", err, tc.want)
					}
					c.Status(http.StatusBadRequest)
				}
			})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPatch, path, strings.NewReader(tc.body)))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("project PATCH returned %d", w.Code)
			}
		})
	}
}
