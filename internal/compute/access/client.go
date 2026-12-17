// Package access 主动向同节点 Platform 请求授权数据，协调执行及终止核对。
package access

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/delivery"
)

type client struct {
	base, secret string
	http         *http.Client
}

var refused = errors.New("access request failed")

func newClient() (client, error) {
	addr, secret, e := delivery.Config()
	if e != nil {
		return client{}, e
	}
	return client{"http://" + addr + "/internal/access/", secret, &http.Client{
		Timeout: 10 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableCompression: true, MaxConnsPerHost: 4, MaxResponseHeaderBytes: 8192, ResponseHeaderTimeout: 10 * time.Second, IdleConnTimeout: 30 * time.Second},
	}}, nil
}

func (c client) request(ctx context.Context, op string, q delivery.Request, token, recovery string) (io.ReadCloser, error) {
	b, e := json.Marshal(q)
	if e != nil {
		return nil, e
	}
	req, e := http.NewRequestWithContext(ctx, "POST", c.base+op, bytes.NewReader(b))
	if e != nil {
		return nil, refused
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Service-Key", c.secret)
	if token != "" {
		req.Header.Set("X-Access-Token", token)
	}
	if recovery != "" {
		req.Header.Set("X-Recovery", recovery)
	}
	resp, e := c.http.Do(req)
	if e != nil {
		return nil, errors.Join(refused, ctx.Err())
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, refused
	}
	return resp.Body, nil
}

func (c client) call(ctx context.Context, op string, j record, token string) (delivery.Reply, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var r delivery.Reply
	body, e := c.request(ctx, op, j.Request, token, j.Recovery)
	if e != nil {
		return r, e
	}
	defer body.Close()
	const limit = 8 << 20
	b, e := io.ReadAll(io.LimitReader(body, limit+1))
	if e != nil || len(b) > limit || json.Unmarshal(b, &r) != nil {
		return r, refused
	}
	return r, nil
}

func (c client) sources(ctx context.Context, t delivery.Ticket, s *rt.Spec) error {
	r, e := c.call(ctx, "manifest", record{Request: delivery.Request{ID: t.ID}}, t.Token)
	if e != nil || len(r.Entries) == 0 || len(r.Entries) > 2000 {
		return refused
	}
	s.InputStreams = make(map[string]rt.Source)
	s.ModelStreams = make(map[string]rt.Source)
	for _, entry := range r.Entries {
		group, path, _ := strings.Cut(entry.Path, "/")
		target := s.InputStreams
		if group == "models" {
			target = s.ModelStreams
		} else if group != "inputs" {
			return refused
		}
		if _, ok := target[path]; ok || !delivery.UUID(entry.File) {
			return refused
		}
		target[path] = rt.Source{Size: entry.Size, SHA256: entry.SHA, Open: func(ctx context.Context) (io.ReadCloser, error) {
			return c.request(ctx, "file", delivery.Request{ID: t.ID, File: entry.File}, t.Token, "")
		}}
	}
	return nil
}
