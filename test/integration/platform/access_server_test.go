package platform_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/redis/go-redis/v9"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/delivery"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/access"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/auth"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
)

// TestAccessServerRestart 在同一对象区重新组装正式 Platform，验证密钥更换和路由隔离。
func TestAccessServerRestart(t *testing.T) {
	f := filesApp(t, nil)
	id := f.upload(t, "abc")
	s := access.Service{Pool: f.db, Files: f.service}
	ticket, e := s.Issue(t.Context(), f.owner, access.Selection{Files: []string{id}})
	checkFile(t, e)
	checkFile(t, f.objects.Close())
	db := redis.NewClient(&redis.Options{Addr: os.Getenv("TEST_REDIS_ADDR"), Password: os.Getenv("TEST_REDIS_PASSWORD")})
	defer db.Close()
	secretFile := filepath.Join(t.TempDir(), "key")
	t.Setenv("ACCESS_SECRET_FILE", secretFile)
	if _, _, e := delivery.Config(); e == nil {
		t.Fatal("missing secret accepted")
	}
	private, e := net.Listen("tcp4", "127.0.0.1:0")
	checkFile(t, e)
	addr := private.Addr().String()
	checkFile(t, private.Close())
	t.Setenv("ACCESS_PORT", strings.Split(addr, ":")[1])
	portal := mockPortal(t)
	old := ""
	for range 2 {
		secret := rand.Text() + rand.Text()
		checkFile(t, os.WriteFile(secretFile, []byte(secret), 0600))
		public, e := net.Listen("tcp4", "127.0.0.1:0")
		checkFile(t, e)
		cfg := config.Config{HTTPAddr: public.Addr().String(), Issuer: portal.URL, CookieName: "ogmp_session"}
		client, e := auth.Discover(t.Context(), cfg)
		checkFile(t, e)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- platform.Serve(ctx, public, cfg, f.cfg, client, f.db, db, slog.Default()) }()
		requireStatus(t, request(t, noRedirect(), "GET", "http://"+cfg.HTTPAddr+"/readyz", nil, nil), 200)
		body, _ := json.Marshal(delivery.Request{ID: ticket.ID, File: id})
		read := func(host, key string) response {
			h := make(http.Header)
			h.Set("X-Service-Key", key)
			h.Set("X-Access-Token", ticket.Token)
			r, e := projectRequest(noRedirect(), "POST", "http://"+host+"/internal/access/file", h, string(body))
			checkFile(t, e)
			return r
		}
		if read(cfg.HTTPAddr, secret).status == 200 || read(addr, old).status != 403 {
			cancel()
			t.Fatal("isolation failed")
		}
		if r := read(addr, secret); r.status != 200 || string(r.body) != "abc" {
			cancel()
			t.Fatal("lost authorization")
		}
		cancel()
		checkFile(t, <-done)
		old = secret
	}
	checkFile(t, s.Revoke(t.Context(), f.owner, ticket.ID))
	f.assertDB(t, "SELECT count(*)=1 FROM data_access WHERE closed_at IS NOT NULL")
}
