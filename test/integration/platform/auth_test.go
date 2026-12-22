package platform_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/auth"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/file"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/user"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/oauth2"
)

const (
	loginPath        = "/api/v1/auth/login"
	mePath           = "/api/v1/users/me"
	csrfHeader       = "X-CSRF-Token"
	sessionPrefix    = "auth:session:"
	statePrefix      = "auth:oidc:state:"
	mockClientID     = "platform-test-client"
	mockClientSecret = "mock-platform-secret"
)

type response struct {
	status  int
	header  http.Header
	cookies []*http.Cookie
	body    []byte
}

func request(t testing.TB, client *http.Client, method, url string, header http.Header, form url.Values, cookies ...*http.Cookie) response {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	if header != nil {
		req.Header = header.Clone()
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	r, err := client.Do(req)
	if err != nil {
		t.Fatalf("request failed (%s): %T", method, err)
	}
	defer r.Body.Close()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{r.StatusCode, r.Header, r.Cookies(), body}
}

func requireStatus(t testing.TB, r response, status int) {
	t.Helper()
	if r.status != status {
		t.Fatalf("HTTP status %d, want %d, body %q", r.status, status, r.body)
	}
}

func location(t testing.TB, r response) *url.URL {
	t.Helper()
	raw := r.header.Get("Location")
	u, err := url.Parse(raw)
	if err != nil || raw == "" {
		t.Fatal("missing or invalid redirect")
	}
	return u
}

func noRedirect() *http.Client {
	return &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func browser(t testing.TB) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := noRedirect()
	client.Jar = jar
	return client
}

// infrastructure 连接真实 PostgreSQL 和 Redis。每次测试使用单独的数据库结构，结束时清理。
func infrastructure(t *testing.T) (*pgxpool.Pool, *redis.Client) {
	t.Helper()
	return migratedInfrastructure(t, 0)
}

func migratedInfrastructure(t *testing.T, version int) (*pgxpool.Pool, *redis.Client) {
	t.Helper()
	dsn, addr := os.Getenv("TEST_DATABASE_URL"), os.Getenv("TEST_REDIS_ADDR")
	if dsn == "" && addr == "" {
		t.Skip("set TEST_DATABASE_URL and TEST_REDIS_ADDR to run PostgreSQL/Redis integration tests")
	}
	if dsn == "" || addr == "" {
		t.Fatal("both TEST_DATABASE_URL and TEST_REDIS_ADDR are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("invalid TEST_DATABASE_URL")
	}
	t.Cleanup(admin.Close)
	suffix := oauth2.GenerateVerifier()
	schema := pgx.Identifier{"test_auth_" + suffix}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create isolated PostgreSQL test schema: %v", err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop isolated test schema: %v", err)
		}
	})
	dbConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid TEST_DATABASE_URL")
	}
	dbConfig.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, dbConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if version == 0 {
		if _, err := pool.Exec(ctx, migrationSQL(t, "fresh")); err != nil {
			t.Fatal(err)
		}
	} else {
		// 仅历史夹具复现原编号链，正常测试与本地新库共用入口。
		files, err := filepath.Glob("../../../migrations/*.up.sql")
		if err != nil || len(files) < version {
			t.Fatal("missing historical migrations", err)
		}
		for i, path := range files[:version] {
			if !strings.HasPrefix(filepath.Base(path), fmt.Sprintf("%06d_", i+1)) {
				t.Fatal(path)
			}
			sql, err := os.ReadFile(path)
			checkFile(t, err)
			if _, err := pool.Exec(ctx, string(sql)); err != nil {
				t.Fatal(path, err)
			}
		}
	}
	rdb := redis.NewClient(&redis.Options{
		Addr: addr, Password: os.Getenv("TEST_REDIS_PASSWORD"), ContextTimeoutEnabled: true,
		DialTimeout: time.Second, ReadTimeout: time.Second, WriteTimeout: time.Second,
	})
	t.Cleanup(func() { _ = rdb.Close() })
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Fatalf("test Redis unavailable: %v", err)
	}
	return pool, rdb
}

type testApp struct {
	server *httptest.Server
	cfg    config.Config
	logs   *lockedBuffer
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func startApp(t *testing.T, pool *pgxpool.Pool, rdb *redis.Client, loginLimit int64) testApp {
	t.Helper()
	return startAppWithPortal(t, pool, rdb, mockPortal(t), loginLimit, true)
}

// startAppWithPortal 将本地 Mock 门户接入与 Platform 服务相同的发现流程和路由。
func startAppWithPortal(t *testing.T, pool *pgxpool.Pool, rdb *redis.Client, portal *httptest.Server, loginLimit int64, pkce bool, files ...*file.Service) testApp {
	t.Helper()
	gin.SetMode(gin.TestMode)
	server := httptest.NewUnstartedServer(nil)
	t.Cleanup(server.Close)
	origin := "http://" + server.Listener.Addr().String()
	cfg := config.Config{
		Origin: origin, CookieName: "ogmp_session", LoginLimit: loginLimit,
		StateTTL: 5 * time.Minute, SessionTTL: time.Hour,
		Issuer: portal.URL, RedirectURL: origin + config.CallbackPath,
		ClientID: mockClientID, ClientSecret: mockClientSecret, PKCE: pkce,
	}
	limits, err := config.LoadData()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Data = limits
	cfg.Model, err = config.LoadModel()
	if err != nil {
		t.Fatal(err)
	}
	client, err := auth.Discover(context.Background(), cfg)
	if err != nil {
		t.Fatalf("discover mock OIDC portal: %v", err)
	}
	logs := &lockedBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	router := platform.Router(cfg, client, pool, rdb, logger)
	for _, service := range files {
		service.Register(router.Group("/api/v1/files"), auth.CurrentUserID)
		service.RegisterRecovery(router.Group("/api/v1/admin/files", auth.RequireRole(user.RoleAdmin)), auth.CurrentUserID)
	}
	router.GET("/api/v1/test-admin", auth.RequireRole(user.RoleAdmin), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	server.Config.Handler = router
	server.Start()
	return testApp{server: server, cfg: cfg, logs: logs}
}

func (app testApp) begin(t testing.TB, b *http.Client, suffix string) string {
	t.Helper()
	r := request(t, b, http.MethodGet, app.server.URL+loginPath+suffix, nil, nil)
	requireStatus(t, r, http.StatusFound)
	if len(r.cookies) != 1 || !r.cookies[0].HttpOnly || r.cookies[0].Path != config.CallbackPath ||
		r.cookies[0].SameSite != http.SameSiteLaxMode || r.cookies[0].Domain != "" {
		t.Fatal("invalid browser binding cookie")
	}
	return location(t, r).String()
}

func validToken(value string) bool {
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(value)
	return err == nil && len(decoded) == 32
}

func cookieNamed(t testing.TB, r response, name string) *http.Cookie {
	t.Helper()
	for _, c := range r.cookies {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("missing cookie %s", name)
	return nil
}

// 检查会话创建、重复登录、权限判断和注销，并确认旧会话编号无法继续使用。
func TestIntegrationLoginSessionAndLogout(t *testing.T) {
	pool, rdb := infrastructure(t)
	app := startApp(t, pool, rdb, 10000)
	ctx := context.Background()
	b := browser(t)
	requireStatus(t, request(t, b, http.MethodGet, app.server.URL+"/healthz", nil, nil), http.StatusOK)
	requireStatus(t, request(t, b, http.MethodGet, app.server.URL+"/readyz", nil, nil), http.StatusOK)
	requireStatus(t, request(t, b, http.MethodGet, app.server.URL+mePath, nil, nil), http.StatusUnauthorized)
	r := app.login(t, b, "test-user")
	requireStatus(t, r, http.StatusFound)
	if location(t, r).String() != mePath {
		t.Fatal("wrong login landing page")
	}
	first := cookieNamed(t, r, app.cfg.CookieName)
	if !first.HttpOnly || first.Path != "/" || first.Domain != "" || first.SameSite != http.SameSiteLaxMode ||
		first.MaxAge != int(app.cfg.SessionTTL.Seconds()) || first.Secure {
		t.Fatal("wrong session cookie policy")
	}
	requireStatus(t, request(t, b, http.MethodGet, app.server.URL+"/api/v1/test-admin", nil, nil), http.StatusForbidden)
	me := request(t, b, http.MethodGet, app.server.URL+mePath, nil, nil)
	requireStatus(t, me, http.StatusOK)
	var u user.User
	if err := json.Unmarshal(me.body, &u); err != nil || u.ID == "" || u.Role != user.RoleUser || u.Username == nil || *u.Username != "test-user" {
		t.Fatalf("unexpected current user: %s", me.body)
	}
	var lastLogin time.Time
	if err := pool.QueryRow(ctx, "SELECT last_login_at FROM users WHERE id = $1::text::uuid", u.ID).Scan(&lastLogin); err != nil || lastLogin.IsZero() {
		t.Fatalf("successful login timestamp missing: %v", err)
	}
	remaining, err := rdb.TTL(ctx, sessionPrefix+first.Value).Result()
	if err != nil || remaining <= 0 || remaining > app.cfg.SessionTTL {
		t.Fatalf("unexpected session TTL: %v, %v", remaining, err)
	}
	r = app.login(t, b, "test-user")
	requireStatus(t, r, http.StatusFound)
	second := cookieNamed(t, r, app.cfg.CookieName)
	if first.Value == second.Value {
		t.Fatal("session ID reused")
	}
	requireStatus(t, request(t, noRedirect(), http.MethodGet, app.server.URL+mePath, nil, nil, first), http.StatusUnauthorized)
	me = request(t, b, http.MethodGet, app.server.URL+mePath, nil, nil)
	requireStatus(t, me, http.StatusOK)
	csrf := me.header.Get(csrfHeader)
	if !validToken(csrf) {
		t.Fatal("missing session CSRF token")
	}
	logoutURL := app.server.URL + "/api/v1/auth/logout"
	for _, headers := range []http.Header{
		nil, {"Origin": {app.cfg.Origin}}, {"Origin": {"https://other.example.test"}, csrfHeader: {csrf}},
		{"Origin": {app.cfg.Origin}, csrfHeader: {oauth2.GenerateVerifier()}},
	} {
		requireStatus(t, request(t, b, http.MethodPost, logoutURL, headers, nil), http.StatusForbidden)
	}
	if _, err := pool.Exec(ctx, "UPDATE users SET role = 'admin' WHERE id = $1::text::uuid", u.ID); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, request(t, b, http.MethodGet, app.server.URL+"/api/v1/test-admin", nil, nil), http.StatusNoContent)
	r = request(t, b, http.MethodPost, logoutURL, http.Header{"Origin": {app.cfg.Origin}, csrfHeader: {csrf}}, nil)
	requireStatus(t, r, http.StatusNoContent)
	if cookieNamed(t, r, app.cfg.CookieName).MaxAge != -1 {
		t.Fatal("session cookie not cleared")
	}
	requireStatus(t, request(t, b, http.MethodPost, logoutURL, http.Header{"Origin": {app.cfg.Origin}, csrfHeader: {csrf}}, nil), http.StatusUnauthorized)
	requireStatus(t, request(t, noRedirect(), http.MethodGet, app.server.URL+mePath, nil, nil, second), http.StatusUnauthorized)
	for _, secret := range []string{csrf, first.Value, second.Value, "legacy_user_id", "issuer", "subject"} {
		if strings.Contains(app.logs.String(), secret) || strings.Contains(string(me.body), secret) {
			t.Fatal("unexpected authentication detail in log or current user response")
		}
	}
}

// 检查临时登录编号的浏览器绑定、过期和一次性使用规则。
func TestIntegrationLoginState(t *testing.T) {
	pool, rdb := infrastructure(t)
	app := startApp(t, pool, rdb, 10000)
	b := browser(t)
	callbackURL := app.server.URL + config.CallbackPath
	requireStatus(t, request(t, b, http.MethodGet, callbackURL+"?code=abc", nil, nil), http.StatusBadRequest)
	authURL := app.begin(t, b, "?return_to=https%3A%2F%2Fother.example.test")
	consentURL, err := url.Parse(authURL)
	if err != nil || consentURL.Query().Has("return_to") {
		t.Fatal("unexpected authorization URL")
	}
	state := consentURL.Query().Get("state")
	callback := callbackURL + "?error=access_denied&state=" + state
	wrongState := callbackURL + "?error=access_denied&state=" + oauth2.GenerateVerifier()
	requireStatus(t, request(t, b, http.MethodGet, wrongState, nil, nil), http.StatusBadRequest)
	requireStatus(t, request(t, browser(t), http.MethodGet, callback, nil, nil), http.StatusBadRequest)
	wrongBrowser := &http.Cookie{Name: "ogmp_oidc_" + state, Value: oauth2.GenerateVerifier()}
	requireStatus(t, request(t, noRedirect(), http.MethodGet, callback, nil, nil, wrongBrowser), http.StatusBadRequest)

	callbackTarget, err := url.Parse(callback)
	if err != nil {
		t.Fatal(err)
	}
	binding := b.Jar.Cookies(callbackTarget)
	if len(binding) != 1 {
		t.Fatal("expected login binding cookie")
	}
	var wg sync.WaitGroup
	results := make(chan string, 2)
	for range 2 {
		wg.Go(func() {
			r := request(t, noRedirect(), http.MethodGet, callback, nil, nil, binding[0])
			requireStatus(t, r, http.StatusBadRequest)
			results <- string(r.body)
		})
	}
	wg.Wait()
	close(results)
	counts := map[string]int{}
	for body := range results {
		counts[body]++
	}
	if counts[`{"error":"authorization_denied"}`] != 1 || counts[`{"error":"invalid_login_transaction"}`] != 1 {
		t.Fatalf("state was not consumed exactly once: %v", counts)
	}

	authURL = app.begin(t, b, "")
	consentURL, err = url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	state = consentURL.Query().Get("state")
	if err := rdb.PExpire(context.Background(), statePrefix+state, time.Millisecond).Err(); err != nil {
		t.Fatal(err)
	}
	waitForExpiry(t, rdb, statePrefix+state)
	r := request(t, b, http.MethodGet, callbackURL+"?error=access_denied&state="+state, nil, nil)
	requireStatus(t, r, http.StatusBadRequest)
	if string(r.body) != `{"error":"invalid_login_transaction"}` || strings.Contains(app.logs.String(), state) {
		t.Fatal("expired state was accepted or leaked in logs")
	}
	requireStatus(t, request(t, b, http.MethodGet, app.server.URL+mePath, nil, nil), http.StatusUnauthorized)
}

func waitForExpiry(t *testing.T, rdb *redis.Client, key string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for {
		count, err := rdb.Exists(ctx, key).Result()
		if err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// 模拟同一个人同时发起登录，检查账号唯一性和禁用后会话是否失效。
func TestIntegrationConcurrentIdentityAndDisable(t *testing.T) {
	pool, rdb := infrastructure(t)
	ctx := context.Background()
	app := startApp(t, pool, rdb, 10000)
	browsers := make([]*http.Client, 6)
	var wg sync.WaitGroup
	for i := range browsers {
		browsers[i] = browser(t)
		wg.Go(func() { requireStatus(t, app.login(t, browsers[i], "test-user"), http.StatusFound) })
	}
	wg.Wait()
	var count int
	var firstID, role, status string
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM users").Scan(&count); err != nil || count != 1 {
		t.Fatalf("concurrent first login created %d users: %v", count, err)
	}
	if err := pool.QueryRow(ctx, "SELECT id::text, role, status FROM users WHERE subject = 'test-user'").Scan(&firstID, &role, &status); err != nil ||
		role != "user" || status != "active" {
		t.Fatalf("wrong first login defaults: %v", err)
	}
	requireStatus(t, app.login(t, browser(t), "another-opaque-subject"), http.StatusFound)
	var secondID string
	var legacy, username *string
	if err := pool.QueryRow(ctx, "SELECT id::text, legacy_user_id, username FROM users WHERE subject = 'another-opaque-subject'").
		Scan(&secondID, &legacy, &username); err != nil || secondID == firstID || legacy != nil || username != nil {
		t.Fatalf("identity merged by email, or optional claims handled incorrectly: %v", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE users SET role = 'admin', status = 'disabled' WHERE subject = 'test-user'"); err != nil {
		t.Fatal(err)
	}
	var before time.Time
	if err := pool.QueryRow(ctx, "SELECT last_login_at FROM users WHERE subject = 'test-user'").Scan(&before); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, request(t, browsers[0], http.MethodGet, app.server.URL+mePath, nil, nil), http.StatusForbidden)
	r := app.login(t, browsers[0], "test-user-updated")
	requireStatus(t, r, http.StatusForbidden)
	for _, c := range r.cookies {
		if c.Name == app.cfg.CookieName {
			t.Fatal("disabled login set a session cookie")
		}
	}
	var displayName string
	var after time.Time
	if err := pool.QueryRow(ctx, "SELECT role, status, display_name, last_login_at FROM users WHERE subject = 'test-user'").
		Scan(&role, &status, &displayName, &after); err != nil ||
		role != "admin" || status != "disabled" || displayName != "Updated portal display name" || !before.Equal(after) {
		t.Fatalf("incorrect profile update for disabled account: %v", err)
	}
}

// 验证会话过期或数据库、Redis 出故障时，受保护接口会拒绝访问。
func TestIntegrationSessionExpiryAndInfrastructureFailure(t *testing.T) {
	pool, rdb := infrastructure(t)
	app := startApp(t, pool, rdb, 10000)
	ctx := context.Background()
	b := browser(t)
	r := app.login(t, b, "test-user")
	requireStatus(t, r, http.StatusFound)
	first := cookieNamed(t, r, app.cfg.CookieName)
	if err := rdb.PExpire(ctx, sessionPrefix+first.Value, time.Millisecond).Err(); err != nil {
		t.Fatal(err)
	}
	waitForExpiry(t, rdb, sessionPrefix+first.Value)
	requireStatus(t, request(t, noRedirect(), http.MethodGet, app.server.URL+mePath, nil, nil, first), http.StatusUnauthorized)
	r = app.login(t, b, "test-user")
	requireStatus(t, r, http.StatusFound)
	if _, err := pool.Exec(ctx, "ALTER TABLE users RENAME TO unavailable_users"); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, request(t, b, http.MethodGet, app.server.URL+mePath, nil, nil), http.StatusInternalServerError)
	requireStatus(t, request(t, b, http.MethodGet, app.server.URL+"/readyz", nil, nil), http.StatusServiceUnavailable)
	if _, err := pool.Exec(ctx, "ALTER TABLE unavailable_users RENAME TO users"); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Close(); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, request(t, b, http.MethodGet, app.server.URL+mePath, nil, nil), http.StatusServiceUnavailable)
	requireStatus(t, request(t, b, http.MethodGet, app.server.URL+loginPath, nil, nil), http.StatusServiceUnavailable)
	requireStatus(t, request(t, b, http.MethodGet, app.server.URL+"/readyz", nil, nil), http.StatusServiceUnavailable)
	requireStatus(t, request(t, b, http.MethodGet, app.server.URL+"/healthz", nil, nil), http.StatusOK)
}

// 用同一来源连续发起登录，检查超过次数后是否返回限流提示。
func TestIntegrationLoginRateLimit(t *testing.T) {
	pool, rdb := infrastructure(t)
	app := startApp(t, pool, rdb, 1)
	handler := app.server.Config.Handler
	b := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, loginPath, nil)
	host := fmt.Sprintf("2001:db8::%x", app.server.Listener.Addr().(*net.TCPAddr).Port)
	r.RemoteAddr = net.JoinHostPort(host, "1234")
	key := "auth:oidc:login-rate:" + host
	t.Cleanup(func() { _ = rdb.Del(context.Background(), key).Err() })
	handler.ServeHTTP(b, r)
	if b.Code != http.StatusFound {
		t.Fatalf("initial login HTTP %d", b.Code)
	}
	b = httptest.NewRecorder()
	handler.ServeHTTP(b, r)
	if b.Code != http.StatusTooManyRequests || b.Header().Get("Retry-After") == "" {
		t.Fatalf("rate limited login HTTP %d", b.Code)
	}
}

// TestIntegrationAuthorizationURL 验证授权参数及 PKCE 开关，再完成实际回调。
func TestIntegrationAuthorizationURL(t *testing.T) {
	pool, rdb := infrastructure(t)
	portal := mockPortal(t)
	for _, tc := range []struct {
		name string
		pkce bool
	}{
		{"PKCE enabled", true},
		{"PKCE disabled", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := startAppWithPortal(t, pool, rdb, portal, 10000, tc.pkce)
			b := browser(t)
			location, err := url.Parse(app.begin(t, b, ""))
			if err != nil {
				t.Fatal("invalid authorization URL")
			}
			q := location.Query()
			for key, value := range map[string]string{
				"client_id": mockClientID, "redirect_uri": app.cfg.RedirectURL,
				"scope": "openid profile email", "response_type": "code",
			} {
				if q.Get(key) != value {
					t.Errorf("wrong authorization field %s", key)
				}
			}
			if !validToken(q.Get("state")) || !validToken(q.Get("nonce")) ||
				q.Has("client_secret") || q.Has("code_verifier") {
				t.Fatal("invalid authorization state, nonce or exposed credential")
			}
			if tc.pkce {
				var tx struct{ Verifier string }
				stored, err := rdb.Get(context.Background(), statePrefix+q.Get("state")).Bytes()
				if err != nil || json.Unmarshal(stored, &tx) != nil || !validToken(tx.Verifier) ||
					q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") != oauth2.S256ChallengeFromVerifier(tx.Verifier) {
					t.Fatal("authorization challenge does not match the stored verifier")
				}
			} else if q.Has("code_challenge") || q.Has("code_challenge_method") {
				t.Fatal("PKCE challenge present when disabled")
			}
			requireStatus(t, app.login(t, b, "test-user"), http.StatusFound)
		})
	}
}

// TestIntegrationPortalErrorMapping 验证换码失败后的平台错误码及未登录状态。
func TestIntegrationPortalErrorMapping(t *testing.T) {
	pool, rdb := infrastructure(t)
	app := startApp(t, pool, rdb, 10000)
	for _, tc := range []struct {
		code, want string
		status     int
	}{
		{"mock-unavailable", "portal_unavailable", http.StatusServiceUnavailable},
		{"mock-rate-limit", "portal_rate_limited", http.StatusTooManyRequests},
		{"mock-timeout", "portal_timeout", http.StatusGatewayTimeout},
		{"mock-invalid-grant", "invalid_authorization_code", http.StatusBadRequest},
		{"mock-malformed-response", "portal_invalid_response", http.StatusBadGateway},
	} {
		t.Run(tc.want, func(t *testing.T) {
			b := browser(t)
			start, err := url.Parse(app.begin(t, b, ""))
			if err != nil {
				t.Fatal("invalid authorization URL")
			}
			query := url.Values{"state": {start.Query().Get("state")}, "code": {tc.code}}
			r := request(t, b, http.MethodGet, app.cfg.RedirectURL+"?"+query.Encode(), nil, nil)
			requireStatus(t, r, tc.status)
			var body struct{ Error string }
			if err := json.Unmarshal(r.body, &body); err != nil || body.Error != tc.want {
				t.Fatalf("unexpected portal error: %q", r.body)
			}
			requireStatus(t, request(t, b, http.MethodGet, app.server.URL+mePath, nil, nil), http.StatusUnauthorized)
		})
	}
}

// TestPortalStartup 通过正式监听器验证离线启动、本地会话和并发恢复。
func TestPortalStartup(t *testing.T) {
	db, redis := infrastructure(t)
	var offline atomic.Bool
	var discoveries atomic.Int32
	portal := controlledPortal(t, func() bool { discoveries.Add(1); return offline.Load() })
	app := startAppWithPortal(t, db, redis, portal, 10000, true)
	b := browser(t)
	owner, h := loginProjectUser(t, app, b, "project-user-a")
	other := browser(t)
	loginProjectUser(t, app, other, "project-user-b")
	pending := browser(t)
	authorize, err := url.Parse(app.begin(t, pending, ""))
	checkFile(t, err)
	callback := config.CallbackPath + "?code=not-exchanged&state=" + url.QueryEscape(authorize.Query().Get("state"))
	offline.Store(true)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	checkFile(t, err)
	cfg := app.cfg
	cfg.HTTPAddr = ln.Addr().String()
	base := "http://" + cfg.HTTPAddr
	cfg.Origin = base
	cfg.RedirectURL = base + config.CallbackPath
	h.Set("Origin", base)
	ctx, cancel := context.WithCancel(t.Context())
	limits := config.File{Root: t.TempDir() + "/storage", MaxSize: 8, Quota: 16, Timeout: time.Minute, PerUser: 1, Global: 2}
	done := make(chan error, 1)
	go func() { done <- platform.Serve(ctx, ln, cfg, limits, nil, db, redis, slog.Default()) }()
	defer func() { cancel(); checkFile(t, <-done) }()
	for _, path := range []string{"/healthz", "/readyz", mePath} {
		requireStatus(t, request(t, b, "GET", base+path, nil, nil), 200)
	}
	r := request(t, b, "GET", base+loginPath, nil, nil)
	requireStatus(t, r, 503)
	expectProjectError(t, r, "portal_unavailable")
	requireStatus(t, request(t, pending, "GET", base+callback, nil, nil), 503)
	requireStatus(t, request(t, pending, "GET", base+callback, nil, nil), 400)
	requireStatus(t, request(t, pending, "GET", base+mePath, nil, nil), 401)
	_, err = db.Exec(ctx, "UPDATE users SET status='disabled' WHERE id=$1::text::uuid", owner)
	checkFile(t, err)
	requireStatus(t, request(t, b, "GET", base+mePath, nil, nil), 403)
	_, err = db.Exec(ctx, "UPDATE users SET status='active' WHERE id=$1::text::uuid", owner)
	checkFile(t, err)
	requireStatus(t, request(t, b, "POST", base+"/api/v1/auth/logout", h, nil), 204)
	requireStatus(t, request(t, b, "GET", base+mePath, nil, nil), 401)
	requireStatus(t, request(t, other, "GET", base+mePath, nil, nil), 200)
	origin, err := url.Parse(base)
	checkFile(t, err)
	for _, cookie := range other.Jar.Cookies(origin) {
		if cookie.Name == cfg.CookieName {
			key := sessionPrefix + cookie.Value
			checkFile(t, redis.PExpire(ctx, key, time.Millisecond).Err())
			waitForExpiry(t, redis, key)
		}
	}
	requireStatus(t, request(t, other, "GET", base+mePath, nil, nil), 401)
	offline.Store(false)
	time.Sleep(1100 * time.Millisecond)
	before := discoveries.Load()
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			resp, e := noRedirect().Get(base + loginPath)
			if e != nil {
				t.Error("login request failed")
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != 302 && resp.StatusCode != 503 {
				t.Error(resp.StatusCode)
			}
		})
	}
	wg.Wait()
	live := testApp{server: &httptest.Server{URL: base}, cfg: cfg}
	loginProjectUser(t, live, b, "project-user-a")
	if discoveries.Load() != before+1 {
		t.Fatal("concurrent discovery storm")
	}
}

// TestPortalTrust 验证错误来源、跨域端点、坏文档和不可信证书均阻止启动。
func TestPortalTrust(t *testing.T) {
	for _, mode := range []string{"issuer", "endpoint", "document", "certificate"} {
		t.Run(mode, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				source := "http://" + r.Host
				issuer, target := source, source
				if mode == "issuer" {
					issuer += "/other"
				}
				if mode == "endpoint" {
					target = "https://example.invalid"
				}
				if mode == "document" {
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{"issuer": issuer, "authorization_endpoint": source + "/a", "token_endpoint": target + "/t", "jwks_uri": source + "/j"})
			})
			newServer := httptest.NewServer
			if mode == "certificate" {
				newServer = httptest.NewTLSServer
			}
			srv := newServer(handler)
			defer srv.Close()
			if _, err := auth.StartupClient(t.Context(), config.Config{Issuer: srv.URL}); err == nil {
				t.Fatal("invalid trust accepted")
			}
		})
	}
}

func migrationSQL(t *testing.T, source string) string {
	t.Helper()
	sql, err := exec.Command("../../../scripts/migrate", source, "--sql").Output()
	checkFile(t, err)
	return string(sql)
}
