package platform_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/project"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"
)

const projectsPath = "/api/v1/projects"
const createHarness = `{"name":"  流域水文模拟研究　","type":"harness"}`

type projectPage struct {
	Items  []project.Project
	Total  int64
	Limit  int
	Offset int64
}

func projectRequest(client *http.Client, method, endpoint string, headers http.Header, body string) (response, error) {
	req, err := http.NewRequest(method, endpoint, strings.NewReader(body))
	if err != nil {
		return response{}, err
	}
	if headers != nil {
		req.Header = headers.Clone()
	}
	if body != "" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	r, err := client.Do(req)
	if err != nil {
		return response{}, err
	}
	defer r.Body.Close()
	data, err := io.ReadAll(r.Body)
	return response{r.StatusCode, r.Header, r.Cookies(), data}, err
}

func sendProject(t *testing.T, client *http.Client, method, endpoint string, headers http.Header, body string, status int) response {
	t.Helper()
	r, err := projectRequest(client, method, endpoint, headers, body)
	if err != nil {
		t.Fatalf("project request failed: %T", err)
	}
	requireStatus(t, r, status)
	return r
}

func readProject(t *testing.T, r response) project.Project {
	t.Helper()
	var p project.Project
	if err := json.Unmarshal(r.body, &p); err != nil || len(p.ID) != 36 || p.CreatedAt.IsZero() || p.UpdatedAt.IsZero() {
		t.Fatalf("invalid project response: %q", r.body)
	}
	return p
}

func readPage(t *testing.T, r response) projectPage {
	t.Helper()
	var p projectPage
	if err := json.Unmarshal(r.body, &p); err != nil || p.Items == nil {
		t.Fatalf("invalid project page: %q", r.body)
	}
	return p
}

func expectProjectError(t *testing.T, r response, code string) {
	t.Helper()
	if string(r.body) != fmt.Sprintf(`{"error":%q}`, code) {
		t.Fatalf("error response %q, want %q", r.body, code)
	}
}

// TestIntegrationProjectLifecycleAndIsolation 验证完整项目生命周期及跨账号隔离。
func TestIntegrationProjectLifecycleAndIsolation(t *testing.T) {
	pool, rdb := infrastructure(t)
	portal := mockPortal(t)
	app := startAppWithPortal(t, pool, rdb, portal, 10000, true)
	a, b := browser(t), browser(t)
	ownerA, headersA := loginProjectUser(t, app, a, "project-user-a")
	ownerB, headersB := loginProjectUser(t, app, b, "project-user-b")
	if ownerA == ownerB {
		t.Fatal("distinct portal identities resolved to one local user")
	}
	ctx := context.Background()
	if _, err := pool.Exec(ctx, "UPDATE users SET role = 'admin' WHERE id::text = $1", ownerB); err != nil {
		t.Fatal(err)
	}
	base := app.server.URL + projectsPath
	harness := readProject(t, sendProject(t, a, "POST", base, headersA, createHarness, 201))
	gee := readProject(t, sendProject(t, a, "POST", base, headersA, `{"name":"流域水文模拟研究","description":"GEE 研究","type":"gee"}`, 201))
	if harness.Name != "流域水文模拟研究" || harness.Description != "" || harness.Type != "harness" ||
		!harness.CreatedAt.Equal(harness.UpdatedAt) || gee.Type != "gee" || gee.Description != "GEE 研究" {
		t.Fatalf("wrong create metadata: %+v %+v", harness, gee)
	}
	harnessURL := base + "/" + harness.ID
	if got := readProject(t, sendProject(t, a, "GET", harnessURL, nil, "", 200)); got != harness {
		t.Fatalf("detail differs from created project: %+v", got)
	}
	all := readPage(t, sendProject(t, a, "GET", base, nil, "", 200))
	if all.Total != 2 || all.Limit != 20 || all.Offset != 0 || len(all.Items) != 2 || all.Items[0].ID != gee.ID {
		t.Fatalf("wrong default page: %+v", all)
	}
	if _, err := pool.Exec(ctx, "UPDATE projects SET updated_at = CURRENT_TIMESTAMP"); err != nil {
		t.Fatal(err)
	}
	first, second := harness.ID, gee.ID
	if first < second {
		first, second = second, first
	}
	for offset, want := range []string{first, second} {
		p := readPage(t, sendProject(t, a, "GET", fmt.Sprintf("%s?limit=1&offset=%d", base, offset), nil, "", 200))
		if p.Total != 2 || p.Offset != int64(offset) || p.Limit != 1 || len(p.Items) != 1 || p.Items[0].ID != want {
			t.Fatalf("wrong tied page: %+v", p)
		}
	}
	p := readPage(t, sendProject(t, a, "GET", base+"?type=gee", nil, "", 200))
	if p.Total != 1 || len(p.Items) != 1 || p.Items[0].ID != gee.ID {
		t.Fatalf("wrong type filter: %+v", p)
	}
	p = readPage(t, sendProject(t, a, "GET", base+"?type=gee&offset=1", nil, "", 200))
	if p.Total != 1 || len(p.Items) != 0 {
		t.Fatalf("wrong empty page beyond end: %+v", p)
	}
	p = readPage(t, sendProject(t, b, "GET", base, nil, "", 200))
	if p.Total != 0 || len(p.Items) != 0 {
		t.Fatalf("other user's projects visible: %+v", p)
	}
	for _, verb := range []string{"GET", "PATCH", "DELETE"} {
		body := ""
		if verb == "PATCH" {
			body = `{"name":"forbidden"}`
		}
		expectProjectError(t, sendProject(t, b, verb, harnessURL, headersB, body, 404), "project_not_found")
		expectProjectError(t, sendProject(t, a, verb, base+"/00000000-0000-0000-0000-000000000000", headersA, body, 404), "project_not_found")
	}
	before := readProject(t, sendProject(t, a, "GET", harnessURL, nil, "", 200))
	renamed := readProject(t, sendProject(t, a, "PATCH", harnessURL, headersA, `{"name":" 水文实验 "}`, 200))
	if renamed.Name != "水文实验" || renamed.Description != "" || renamed.Type != harness.Type ||
		renamed.CreatedAt != harness.CreatedAt || !renamed.UpdatedAt.After(before.UpdatedAt) {
		t.Fatalf("wrong rename result: %+v", renamed)
	}
	described := readProject(t, sendProject(t, a, "PATCH", harnessURL, headersA, `{"description":"研究说明"}`, 200))
	if described.Description != "研究说明" || described.Name != renamed.Name {
		t.Fatalf("wrong description update: %+v", described)
	}
	cleared := readProject(t, sendProject(t, a, "PATCH", harnessURL, headersA, `{"description":""}`, 200))
	if cleared.Description != "" || cleared.Name != renamed.Name {
		t.Fatalf("wrong description clear: %+v", cleared)
	}

	// 重建 HTTP 服务、路由和连接池，通过同一数据库验证项目持久化。
	dbConfig := pool.Config()
	app.server.Close()
	pool.Close()
	reopened, err := pgxpool.NewWithConfig(ctx, dbConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reopened.Close)
	app = startAppWithPortal(t, reopened, rdb, portal, 10000, true)
	headersA.Set("Origin", app.cfg.Origin)
	base = app.server.URL + projectsPath
	harnessURL = base + "/" + harness.ID
	if got := readProject(t, sendProject(t, a, "GET", harnessURL, nil, "", 200)); got != cleared {
		t.Fatalf("restarted app returned different metadata: %+v", got)
	}
	if r := sendProject(t, a, "DELETE", harnessURL, headersA, "", 204); len(r.body) != 0 {
		t.Fatal("delete response should have no body")
	}
	for _, verb := range []string{"GET", "PATCH", "DELETE"} {
		body := ""
		if verb == "PATCH" {
			body = `{"description":"deleted"}`
		}
		expectProjectError(t, sendProject(t, a, verb, harnessURL, headersA, body, 404), "project_not_found")
	}
	p = readPage(t, sendProject(t, a, "GET", base, nil, "", 200))
	if p.Total != 1 || len(p.Items) != 1 || p.Items[0].ID != gee.ID {
		t.Fatalf("deleted project visible: %+v", p)
	}
	var owner string
	var deleted bool
	if err := reopened.QueryRow(ctx, "SELECT owner_id::text, deleted_at IS NOT NULL FROM projects WHERE id::text = $1", harness.ID).
		Scan(&owner, &deleted); err != nil || owner != ownerA || !deleted {
		t.Fatalf("soft-deleted row missing or incorrect: %v", err)
	}
}

// TestIntegrationProjectValidationAndSecurity 在真实认证链路上验证参数和写操作保护。
func TestIntegrationProjectValidationAndSecurity(t *testing.T) {
	pool, rdb := infrastructure(t)
	portal := mockPortal(t)
	app := startAppWithPortal(t, pool, rdb, portal, 10000, true)
	a := browser(t)
	owner, headers := loginProjectUser(t, app, a, "project-user-a")
	base := app.server.URL + projectsPath
	p := readProject(t, sendProject(t, a, "POST", base, headers, createHarness, 201))
	detail := base + "/" + p.ID
	for _, tc := range []struct{ name, verb, url, body, code string }{
		{"empty name", "POST", base, `{"name":"","type":"gee"}`, "invalid_project_parameters"},
		{"whitespace name", "POST", base, `{"name":"　\t ","type":"gee"}`, "invalid_project_parameters"},
		{"long name", "POST", base, fmt.Sprintf(`{"name":%q,"type":"gee"}`, strings.Repeat("界", 129)), "invalid_project_parameters"},
		{"long description", "PATCH", detail, fmt.Sprintf(`{"description":%q}`, strings.Repeat("界", 4097)), "invalid_project_parameters"},
		{"invalid type", "POST", base, `{"name":"test","type":"GEE"}`, "invalid_project_parameters"},
		{"bad UUID", "GET", base + "/not-a-uuid", "", "invalid_project_parameters"},
		{"wrong UUID punctuation", "GET", base + "/" + strings.Replace(p.ID, "-", "x", 1), "", "invalid_project_parameters"},
		{"empty patch", "PATCH", detail, `{}`, "invalid_project_parameters"},
		{"empty patch body", "PATCH", detail, "", "invalid_project_request"},
		{"empty patch name", "PATCH", detail, `{"name":""}`, "invalid_project_parameters"},
		{"null name", "PATCH", detail, `{"name":null}`, "invalid_project_request"},
		{"null description", "POST", base, `{"name":"test","description":null,"type":"gee"}`, "invalid_project_request"},
		{"create owner", "POST", base, `{"name":"test","type":"gee","owner_id":"x"}`, "invalid_project_request"},
		{"patch owner", "PATCH", detail, `{"owner_id":"x"}`, "invalid_project_request"},
		{"patch type", "PATCH", detail, `{"type":"gee"}`, "invalid_project_request"},
		{"wrong field type", "PATCH", detail, `{"name":123}`, "invalid_project_request"},
		{"unknown field", "PATCH", detail, `{"Name":"test"}`, "invalid_project_request"},
		{"duplicate field", "PATCH", detail, `{"name":"test","name":"test"}`, "invalid_project_request"},
		{"malformed JSON", "PATCH", detail, `{"name":`, "invalid_project_request"},
		{"multiple objects", "PATCH", detail, `{"name":"test"} {}`, "invalid_project_request"},
		{"array", "PATCH", detail, `[]`, "invalid_project_request"},
		{"NUL", "PATCH", detail, `{"description":"\u0000"}`, "invalid_project_request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectProjectError(t, sendProject(t, a, tc.verb, tc.url, headers, tc.body, 400), tc.code)
		})
	}
	for _, query := range []string{"limit=0", "limit=101", "limit=x", "offset=-1", "offset=9223372036854775808", "limit=", "type=other", "type=", "limit=1&limit=2", "unknown=x"} {
		expectProjectError(t, sendProject(t, a, "GET", base+"?"+query, nil, "", 400), "invalid_project_parameters")
	}
	longName := strings.Repeat("界", 128)
	longDescription := strings.Repeat("🌍", 4096)
	escaped := strings.Repeat(`\ud83c\udf0d`, 4096)
	valid := fmt.Sprintf(`{"name":%q,"description":"%s"}`, longName, escaped)
	got := readProject(t, sendProject(t, a, "PATCH", detail, headers, valid, 200))
	if got.Name != longName || got.Description != longDescription {
		t.Fatal("valid Unicode field limits were not preserved")
	}
	for _, tc := range []struct{ verb, url, body string }{
		{"GET", base, ""}, {"GET", detail, ""}, {"POST", base, createHarness},
		{"PATCH", detail, `{"name":"blocked"}`}, {"DELETE", detail, ""},
	} {
		expectProjectError(t, sendProject(t, noRedirect(), tc.verb, tc.url, headers, tc.body, 401), "authentication_required")
		if tc.verb == "GET" {
			continue
		}
		for _, denied := range []http.Header{
			{"Origin": {app.cfg.Origin}},
			{"Origin": {app.cfg.Origin}, csrfHeader: {oauth2.GenerateVerifier()}},
			{"Origin": {"https://other.example"}, csrfHeader: {headers.Get(csrfHeader)}},
			{csrfHeader: {headers.Get(csrfHeader)}},
		} {
			expectProjectError(t, sendProject(t, a, tc.verb, tc.url, denied, tc.body, 403), "csrf_rejected")
		}
	}
	ctx := context.Background()
	if _, err := pool.Exec(ctx, "UPDATE users SET status='disabled' WHERE id::text=$1", owner); err != nil {
		t.Fatal(err)
	}
	expectProjectError(t, sendProject(t, a, "GET", detail, nil, "", 403), "user_disabled")
	expectProjectError(t, sendProject(t, a, "DELETE", detail, headers, "", 403), "user_disabled")
	cookies := a.Jar.Cookies(locationFromURL(t, detail))
	for _, cookie := range cookies {
		if cookie.Name == app.cfg.CookieName {
			key := sessionPrefix + cookie.Value
			if err := rdb.PExpire(ctx, key, time.Millisecond).Err(); err != nil {
				t.Fatal(err)
			}
			waitForExpiry(t, rdb, key)
		}
	}
	expectProjectError(t, sendProject(t, a, "GET", base, nil, "", 401), "authentication_required")
}

func locationFromURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// TestIntegrationProjectDatabaseConstraintsAndFailure 直接验证数据库约束，再检查依赖故障的 HTTP 响应。
func TestIntegrationProjectDatabaseConstraintsAndFailure(t *testing.T) {
	pool, rdb := infrastructure(t)
	portal := mockPortal(t)
	app := startAppWithPortal(t, pool, rdb, portal, 10000, true)
	a := browser(t)
	owner, headers := loginProjectUser(t, app, a, "project-user-a")
	base := app.server.URL + projectsPath
	p := readProject(t, sendProject(t, a, "POST", base, headers, createHarness, 201))
	ctx := context.Background()
	for _, tc := range []struct {
		sql, code string
		args      []any
	}{
		{"INSERT INTO projects (id, owner_id, name, type) VALUES ($1::text::uuid, $2::text::uuid, 'valid', 'gee')", "23505", []any{p.ID, owner}},
		{"INSERT INTO projects (owner_id, name, type) VALUES (NULL, 'valid', 'gee')", "23502", nil},
		{"INSERT INTO projects (owner_id, name, type) VALUES ('00000000-0000-0000-0000-000000000000', 'x', 'gee')", "23503", nil},
		{"INSERT INTO projects (owner_id, name, type) VALUES ($1::text::uuid, NULL, 'gee')", "23502", []any{owner}},
		{"INSERT INTO projects (owner_id, name, type) VALUES ($1::text::uuid, ' ', 'gee')", "23514", []any{owner}},
		{"INSERT INTO projects (owner_id, name, type) VALUES ($1::text::uuid, repeat('界', 129), 'gee')", "22001", []any{owner}},
		{"INSERT INTO projects (owner_id, name, type) VALUES ($1::text::uuid, 'valid', 'unknown')", "23514", []any{owner}},
		{"UPDATE projects SET description = repeat('界', 4097) WHERE id::text = $1", "23514", []any{p.ID}},
		{"DELETE FROM users WHERE id::text = $1", "23503", []any{owner}},
	} {
		_, err := pool.Exec(ctx, tc.sql, tc.args...)
		var dbErr *pgconn.PgError
		if !errors.As(err, &dbErr) || dbErr.Code != tc.code {
			t.Errorf("constraint SQL %s: expected %s, got %v", tc.sql, tc.code, err)
		}
	}
	if _, err := pool.Exec(ctx, "ALTER TABLE projects RENAME TO unavailable_projects"); err != nil {
		t.Fatal(err)
	}
	expectProjectError(t, sendProject(t, a, "GET", base, nil, "", 500), "database_error")
	expectProjectError(t, sendProject(t, a, "GET", app.server.URL+"/readyz", nil, "", 503), "not_ready")
	if _, err := pool.Exec(ctx, "ALTER TABLE unavailable_projects RENAME TO projects"); err != nil {
		t.Fatal(err)
	}
	sendProject(t, a, "GET", app.server.URL+"/readyz", nil, "", 200)
	badDB := pool.Config()
	badDB.ConnConfig.DialFunc = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", t.TempDir()+"/missing-postgres.sock")
	}
	offline, err := pgxpool.NewWithConfig(ctx, badDB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(offline.Close)
	offlineApp := startAppWithPortal(t, offline, rdb, portal, 10000, true)
	expectProjectError(t, sendProject(t, a, "GET", offlineApp.server.URL+projectsPath, nil, "", 503), "database_unavailable")
	if err := rdb.Close(); err != nil {
		t.Fatal(err)
	}
	expectProjectError(t, sendProject(t, a, "GET", base, nil, "", 503), "session_store_unavailable")
	expectProjectError(t, sendProject(t, a, "POST", base, headers, createHarness, 503), "session_store_unavailable")
}

// TestIntegrationProjectConcurrency 验证并发创建的归属，以及部分更新与软删除的并发行为。
func TestIntegrationProjectConcurrency(t *testing.T) {
	pool, rdb := infrastructure(t)
	portal := mockPortal(t)
	app := startAppWithPortal(t, pool, rdb, portal, 10000, true)
	a, b := browser(t), browser(t)
	ownerA, headersA := loginProjectUser(t, app, a, "project-user-a")
	ownerB, headersB := loginProjectUser(t, app, b, "project-user-b")
	base := app.server.URL + projectsPath
	ctx := context.Background()
	type operation struct {
		client          *http.Client
		headers         http.Header
		verb, url, body string
	}
	runTogether := func(operations []operation) []response {
		t.Helper()
		results := make([]response, len(operations))
		// 等所有请求的协程创建完毕后再一起放行，增加请求重叠执行的机会。
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i, op := range operations {
			wg.Go(func() {
				<-start
				r, err := projectRequest(op.client, op.verb, op.url, op.headers, op.body)
				if err != nil {
					t.Errorf("concurrent %s: %T", op.verb, err)
					return
				}
				results[i] = r
			})
		}
		close(start)
		wg.Wait()
		return results
	}

	var creates []operation
	for range 12 {
		creates = append(creates, operation{a, headersA, "POST", base, createHarness},
			operation{b, headersB, "POST", base, `{"name":"GEE","type":"gee"}`})
	}
	seen := make(map[string]bool)
	var firstID string
	for i, r := range runTogether(creates) {
		requireStatus(t, r, 201)
		p := readProject(t, r)
		if seen[p.ID] {
			t.Fatalf("duplicate project ID %s", p.ID)
		}
		seen[p.ID] = true
		if i == 0 {
			firstID = p.ID
		}
		want := ownerA
		if i%2 == 1 {
			want = ownerB
		}
		var owner string
		if err := pool.QueryRow(ctx, "SELECT owner_id::text FROM projects WHERE id::text = $1", p.ID).Scan(&owner); err != nil || owner != want {
			t.Fatalf("wrong project owner: %v", err)
		}
	}
	detail := base + "/" + firstID
	for _, r := range runTogether([]operation{
		{a, headersA, "PATCH", detail, `{"name":"并发名称"}`},
		{a, headersA, "PATCH", detail, `{"description":"并发描述"}`},
	}) {
		requireStatus(t, r, 200)
	}
	final := readProject(t, sendProject(t, a, "GET", detail, nil, "", 200))
	if final.Name != "并发名称" || final.Description != "并发描述" {
		t.Fatalf("concurrent update was lost: %+v", final)
	}
	deletion := runTogether([]operation{
		{a, headersA, "PATCH", detail, `{"name":"与删除并发"}`},
		{a, headersA, "DELETE", detail, ""},
	})
	requireStatus(t, deletion[1], 204)
	if deletion[0].status != 200 {
		requireStatus(t, deletion[0], 404)
		expectProjectError(t, deletion[0], "project_not_found")
	}
	sendProject(t, a, "GET", detail, nil, "", 404)
	var deleted bool
	if err := pool.QueryRow(ctx, "SELECT deleted_at IS NOT NULL FROM projects WHERE id::text = $1", firstID).Scan(&deleted); err != nil || !deleted {
		t.Fatalf("concurrent mutation lost soft delete: %v", err)
	}
}
