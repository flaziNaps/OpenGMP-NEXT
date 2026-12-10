package auth

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"golang.org/x/oauth2"
)

// testClient 提供测试用的授权地址和配置。这些用例只检查请求构造与错误处理。
func testClient(redirectURL string) *Client {
	return &Client{
		oauth: oauth2.Config{
			ClientID: "test-client", RedirectURL: redirectURL,
			Scopes:   []string{"openid", "profile", "email"},
			Endpoint: oauth2.Endpoint{AuthURL: config.PortalIssuer + "/authorize"},
		},
		pkce: true,
	}
}

func newTransaction() loginTransaction {
	return loginTransaction{Nonce: oauth2.GenerateVerifier(), Verifier: oauth2.GenerateVerifier()}
}

// 检查浏览器跳转地址是否包含所需的登录参数，以及 PKCE 开关是否生效。
func TestAuthorizationURL(t *testing.T) {
	redirect := "http://localhost:8080" + config.CallbackPath
	client := testClient(redirect)
	tx := newTransaction()
	u, err := url.Parse(client.authorizationURL("test-state", tx))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	for k, v := range map[string]string{
		"client_id": "test-client", "redirect_uri": redirect, "scope": "openid profile email",
		"response_type": "code", "state": "test-state", "nonce": tx.Nonce,
		"code_challenge_method": "S256", "code_challenge": oauth2.S256ChallengeFromVerifier(tx.Verifier),
	} {
		if q.Get(k) != v {
			t.Errorf("wrong authorization field %s", k)
		}
	}
	if q.Has("client_secret") || q.Has("code_verifier") {
		t.Fatal("secret in authorization URL")
	}
	client.pkce = false
	u, err = url.Parse(client.authorizationURL("test-state", tx))
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Has("code_challenge") || u.Query().Has("code_challenge_method") {
		t.Fatal("PKCE challenge present when disabled")
	}
}

// 检查门户或网络故障是否会变成平台定义的错误。
func TestPortalErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		cause, want error
	}{
		{errPortalUnavailable, errPortalUnavailable},
		{errPortalRateLimit, errPortalRateLimit},
		{context.DeadlineExceeded, errPortalTimeout},
		{&oauth2.RetrieveError{
			Response:  &http.Response{StatusCode: http.StatusBadRequest},
			ErrorCode: "invalid_grant",
		}, errInvalidGrant},
		{errors.New("private provider details"), errPortalResponse},
	} {
		if got := portalError(context.Background(), tc.cause); got != tc.want {
			t.Errorf("portalError(%T) = %v, want %v", tc.cause, got, tc.want)
		}
	}
}
