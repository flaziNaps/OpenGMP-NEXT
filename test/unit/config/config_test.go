package config_test

import (
	"testing"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
)

// 检查生产环境配置，并逐一验证不安全或书写错误的设置会被拒绝。
func TestProductionConfig(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("HTTP_ADDR", "127.0.0.1:8080")
	t.Setenv("REDIS_ADDR", "127.0.0.1:6379")
	t.Setenv("OIDC_ISSUER", config.PortalIssuer)
	t.Setenv("OIDC_CLIENT_ID", "registered-client")
	t.Setenv("OIDC_CLIENT_SECRET", "test-only")
	t.Setenv("OIDC_REDIRECT_URL", "https://platform.example.test"+config.CallbackPath)
	t.Setenv("AUTH_COOKIE_SECURE", "true")
	t.Setenv("AUTH_COOKIE_NAME", "ogmp_session")
	t.Setenv("AUTH_PKCE_ENABLED", "false")
	t.Setenv("OIDC_USERINFO_ENABLED", "false")
	t.Setenv("AUTH_STATE_TTL", "5m")
	t.Setenv("AUTH_SESSION_TTL", "1h")
	t.Setenv("AUTH_LOGIN_LIMIT_PER_MINUTE", "60")
	cfg, err := config.Load()
	if err != nil || cfg.Origin != "https://platform.example.test" {
		t.Fatalf("load production config: origin=%s, err=%v", cfg.Origin, err)
	}
	for _, tc := range []struct{ key, value string }{
		{"APP_ENV", "produtcion"},
		{"HTTP_ADDR", ""},
		{"REDIS_ADDR", ":6379"},
		{"OIDC_ISSUER", "http://geomodeling.njnu.edu.cn/ogms-api/oidc"},
		{"OIDC_ISSUER", "https://portal.example.test"},
		{"OIDC_ISSUER", "http://127.0.0.1:9000/oidc"},
		{"OIDC_REDIRECT_URL", "http://platform.example.test" + config.CallbackPath},
		{"OIDC_REDIRECT_URL", "https://platform.example.test" + config.CallbackPath + "?next=1"},
		{"OIDC_CLIENT_SECRET", ""},
		{"AUTH_COOKIE_SECURE", "false"},
		{"AUTH_COOKIE_NAME", "bad cookie"},
		{"AUTH_STATE_TTL", "0s"},
		{"AUTH_SESSION_TTL", "-1h"},
		{"AUTH_LOGIN_LIMIT_PER_MINUTE", "0"},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			if _, err := config.Load(); err == nil {
				t.Fatal("unsafe configuration accepted")
			}
		})
	}
}

// 检查本地环境中 HTTP 回调只能使用本机地址，且身份来源仍必须是 OpenGMS。
func TestDevelopmentCallbackOnlyOnLoopback(t *testing.T) {
	cfg := config.Config{Env: "development", Issuer: config.PortalIssuer,
		ClientID: "test-client", ClientSecret: "test-only", RedirectURL: "http://localhost:8080" + config.CallbackPath,
		CookieName: "ogmp_session"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.RedirectURL = "http://example.test" + config.CallbackPath
	if err := cfg.Validate(); err == nil {
		t.Fatal("non-loopback HTTP callback accepted")
	}
	cfg.RedirectURL = "http://localhost:8080" + config.CallbackPath
	cfg.Issuer = "http://localhost:9000/oidc"
	if err := cfg.Validate(); err == nil {
		t.Fatal("untrusted development issuer accepted")
	}
}
