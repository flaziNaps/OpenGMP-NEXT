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
	"strings"
	"time"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/delivery"
)

// Handler 只能挂在独立回环监听器上，业务签发不注册 HTTP 路由。
func (s Service) Handler(secret string) http.Handler {
	slots := make(chan struct{}, 8)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != "POST" || len(r.Header.Values("X-Service-Key")) != 1 || len(secret) < 32 || subtle.ConstantTimeCompare([]byte(secret), []byte(r.Header.Get("X-Service-Key"))) != 1 {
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
		op, ok := strings.CutPrefix(r.URL.Path, "/internal/access/")
		if !ok || r.URL.RawQuery != "" {
			w.WriteHeader(404)
			return
		}
		if op != "manifest" && op != "file" && op != "finish" {
			w.WriteHeader(404)
			return
		}
		if len(r.Header.Values("X-Access-Token")) != 1 || len(r.Header.Get("X-Access-Token")) != 52 {
			w.WriteHeader(403)
			return
		}
		token := r.Header.Get("X-Access-Token")
		var reply delivery.Reply
		var err error
		switch op {
		case "manifest", "file":
			if (op == "file" && !delivery.UUID(q.File)) || (op == "manifest" && q.File != "") {
				w.WriteHeader(400)
				return
			}
			var f io.ReadCloser
			reply, f, err = s.read(ctx, q, token)
			if err == unavailable {
				w.WriteHeader(503)
				return
			}
			if err == nil && op == "file" {
				defer f.Close()
				w.Header().Set("Content-Type", "application/octet-stream")
				if _, e := io.CopyBuffer(w, struct{ io.Reader }{f}, make([]byte, 64<<10)); e != nil {
					panic(http.ErrAbortHandler)
				}
				return
			}
		case "finish":
			if q.File != "" {
				w.WriteHeader(400)
				return
			}
			err = s.close(ctx, q.ID, "digest=$2", digest(token))
			if err == nil {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		if err != nil {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		// 禁用 HTML 转义，避免合法路径经转义后超出客户端清单字节预算。
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(reply)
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
