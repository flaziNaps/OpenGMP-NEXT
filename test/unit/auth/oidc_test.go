package auth_test

import (
	"context"
	"testing"
	"time"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/auth"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
)

// TestDiscoveryDeadline 使用已过期的上下文验证门户发现的超时处理。
func TestDiscoveryDeadline(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, err := auth.Discover(ctx, config.Config{Issuer: config.PortalIssuer})
	if err == nil || err.Error() != "identity provider timed out" {
		t.Fatalf("OIDC discovery returned %v, want timeout", err)
	}
}
