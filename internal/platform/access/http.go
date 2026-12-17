package access

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/delivery"
)

var keyPattern = regexp.MustCompile("^[a-z2-7]{26}$")
var containerPattern = regexp.MustCompile("^[a-f0-9]{64}$")

// Handler 只能挂在独立回环监听器上，业务签发不注册 HTTP 路由。
func (s Service) Handler(secret string) http.Handler {
	slots := make(chan struct{}, 8)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != "POST" || len(secret) < 32 || subtle.ConstantTimeCompare([]byte(secret), []byte(r.Header.Get("X-Service-Key"))) != 1 {
			w.WriteHeader(403)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			w.WriteHeader(429)
			return
		}
		var q delivery.Request
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&q) != nil || dec.Decode(new(any)) != io.EOF || !delivery.UUID(q.ID) {
			w.WriteHeader(400)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		op := strings.TrimPrefix(r.URL.Path, "/internal/access/")
		token, recovery := r.Header.Get("X-Access-Token"), r.Header.Get("X-Recovery")
		var reply delivery.Reply
		var err error
		switch op {
		case "manifest", "file":
			if (op == "file" && !delivery.UUID(q.File)) || (op == "manifest" && q.File != "") {
				w.WriteHeader(400)
				return
			}
			var key string
			reply, key, err = s.read(ctx, q, token)
			if err == nil && op == "file" {
				f, e := s.Objects.Open(ctx, key)
				if e != nil {
					w.WriteHeader(503)
					return
				}
				defer f.Close()
				w.Header().Set("Content-Type", "application/octet-stream")
				if _, e = io.CopyBuffer(w, struct{ io.Reader }{f}, make([]byte, 64<<10)); e != nil {
					panic(http.ErrAbortHandler)
				}
				return
			}
		case "abandon", "claim", "grant", "status", "release":
			if len(recovery) != 52 || !keyPattern.MatchString(q.Key) || ((op == "grant" || op == "release") && !containerPattern.MatchString(q.Container)) {
				w.WriteHeader(403)
				return
			}
			reply, err = s.transition(ctx, op, q, token, recovery)
		default:
			w.WriteHeader(404)
			return
		}
		if err != nil {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
	})
}

// Listen 启动专用监听及过期扫描。关闭时等待在途读取退出。
func (s Service) Listen(parent context.Context, logger *slog.Logger) (func(), error) {
	addr, secret, e := delivery.Config()
	if e != nil {
		return nil, e
	}
	l, e := net.Listen("tcp4", addr)
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithCancel(parent)
	srv := &http.Server{Handler: s.Handler(secret), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Minute, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			if e := s.Sweep(ctx); e != nil && ctx.Err() == nil {
				logger.Error("授权过期扫描失败")
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	go func() {
		if e := srv.Serve(l); !errors.Is(e, http.ErrServerClosed) {
			logger.Error("交付监听中断")
		}
	}()
	return func() { cancel(); _ = srv.Shutdown(context.Background()); <-done }, nil
}
