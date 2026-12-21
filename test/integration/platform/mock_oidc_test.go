package platform_test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"golang.org/x/oauth2"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
)

// mockPortal 提供发现文档、授权跳转、一次性授权码和签名公钥。
func mockPortal(t *testing.T) *httptest.Server {
	return controlledPortal(t, nil)
}

func controlledPortal(t *testing.T, offline func() bool) *httptest.Server {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signingKey := jose.JSONWebKey{Key: key, KeyID: "mock-project-key", Algorithm: string(jose.RS256), Use: "sig"}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: signingKey}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server := httptest.NewUnstartedServer(mux)
	issuer := "http://" + server.Listener.Addr().String()
	type authorization struct{ account, nonce, challenge, redirect string }
	var codes sync.Map
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		if offline != nil && offline() {
			http.Error(w, "unavailable", 503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token",
			"jwks_uri": issuer + "/jwks",
		})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		redirect, err := url.Parse(q.Get("redirect_uri"))
		if err != nil || redirect.Hostname() != "127.0.0.1" || redirect.Path != config.CallbackPath ||
			q.Get("client_id") != mockClientID || q.Get("response_type") != "code" ||
			q.Get("state") == "" || q.Get("nonce") == "" ||
			(q.Get("code_challenge") != "" && q.Get("code_challenge_method") != "S256") {
			http.Error(w, "invalid authorization", http.StatusBadRequest)
			return
		}
		account := q.Get("mock_user")
		switch account {
		case "project-user-a", "project-user-b", "test-user", "another-opaque-subject", "test-user-updated":
		default:
			http.Error(w, "invalid mock user", http.StatusBadRequest)
			return
		}
		code := oauth2.GenerateVerifier()
		codes.Store(code, authorization{account, q.Get("nonce"), q.Get("code_challenge"), redirect.String()})
		redirect.RawQuery = url.Values{"code": {code}, "state": {q.Get("state")}}.Encode()
		http.Redirect(w, r, redirect.String(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		client, secret, ok := r.BasicAuth()
		if !ok || client != mockClientID || secret != mockClientSecret ||
			r.Method != http.MethodPost || r.FormValue("grant_type") != "authorization_code" {
			http.Error(w, "invalid exchange", http.StatusBadRequest)
			return
		}
		code := r.FormValue("code")
		switch code {
		case "mock-unavailable":
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case "mock-rate-limit":
			w.WriteHeader(http.StatusTooManyRequests)
			return
		case "mock-timeout":
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		case "mock-malformed-response":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{}"))
			return
		}
		// 授权码一旦提交换取令牌便不可重用，同时取出绑定的回调和 PKCE 参数。
		value, ok := codes.LoadAndDelete(code)
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		grant := value.(authorization)
		verifier := r.FormValue("code_verifier")
		if r.FormValue("redirect_uri") != grant.redirect ||
			(grant.challenge != "" && oauth2.S256ChallengeFromVerifier(verifier) != grant.challenge) ||
			(grant.challenge == "" && verifier != "") {
			http.Error(w, "invalid code binding", http.StatusBadRequest)
			return
		}
		now := time.Now()
		claims := map[string]any{
			"iss": issuer, "aud": client, "sub": grant.account, "nonce": grant.nonce,
			"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
		}
		switch grant.account {
		case "test-user", "test-user-updated":
			claims["sub"] = "test-user"
			claims["preferred_username"] = "test-user"
			claims["email"] = "test-user@example.test"
			if grant.account == "test-user-updated" {
				claims["name"] = "Updated portal display name"
			}
		case "another-opaque-subject":
			claims["email"] = "test-user@example.test"
		}
		payload, _ := json.Marshal(claims)
		signed, err := signer.Sign(payload)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		token, err := signed.CompactSerialize()
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "mock-access", "token_type": "Bearer", "id_token": token})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{signingKey.Public()}})
	})
	server.Start()
	t.Cleanup(server.Close)
	return server
}

// login 让带 Cookie Jar 的测试客户端依次访问登录入口、Mock 门户和平台回调。
func (app testApp) login(t testing.TB, b *http.Client, account string) response {
	t.Helper()
	authorize, err := url.Parse(app.begin(t, b, ""))
	if err != nil {
		t.Fatal("invalid authorization URL")
	}
	q := authorize.Query()
	q.Set("mock_user", account)
	authorize.RawQuery = q.Encode()
	r := request(t, b, http.MethodGet, authorize.String(), nil, nil)
	requireStatus(t, r, http.StatusFound)
	return request(t, b, http.MethodGet, location(t, r).String(), nil, nil)
}

func loginProjectUser(t *testing.T, app testApp, b *http.Client, subject string) (string, http.Header) {
	t.Helper()
	r := app.login(t, b, subject)
	requireStatus(t, r, http.StatusFound)
	sessionCookie := cookieNamed(t, r, app.cfg.CookieName)
	if !sessionCookie.HttpOnly || sessionCookie.Path != "/" || !validToken(sessionCookie.Value) {
		t.Fatal("invalid platform session cookie")
	}
	r = request(t, b, http.MethodGet, app.server.URL+mePath, nil, nil)
	requireStatus(t, r, http.StatusOK)
	var me struct{ ID string }
	if err := json.Unmarshal(r.body, &me); err != nil || len(me.ID) != 36 || strings.Contains(string(r.body), subject) {
		t.Fatal("expected local user UUID from users/me")
	}
	if !validToken(r.header.Get(csrfHeader)) {
		t.Fatal("users/me did not return a CSRF token")
	}
	return me.ID, http.Header{"Origin": {app.cfg.Origin}, csrfHeader: {r.header.Get(csrfHeader)}}
}
