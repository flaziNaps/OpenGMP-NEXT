// Package access 主动向同节点 Platform 请求授权数据，交付结束后由可信调用方控制本地执行。
package access

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	rt "github.com/flaziNaps/OpenGMP-NEXT/internal/compute/runtime"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/delivery"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/inputpath"
)

type client struct {
	base, secret string
	http         *http.Client
	runBytes     int64
}

var refused = errors.New("access request failed")

func newClient(runBytes int64) (client, error) {
	addr, secret, e := delivery.Config()
	if e != nil {
		return client{}, e
	}
	return client{"http://" + addr + "/internal/access/", secret, &http.Client{
		Timeout: 10 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableCompression: true, MaxConnsPerHost: 4, MaxResponseHeaderBytes: 8192, ResponseHeaderTimeout: 10 * time.Second, IdleConnTimeout: 30 * time.Second},
	}, runBytes}, nil
}

func (c client) request(ctx context.Context, op string, q delivery.Request, token string) (io.ReadCloser, error) {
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
	resp, e := c.http.Do(req)
	if e != nil {
		return nil, errors.Join(refused, ctx.Err())
	}
	want := http.StatusOK
	if op == "finish" {
		want = http.StatusNoContent
	}
	if resp.StatusCode != want {
		resp.Body.Close()
		return nil, refused
	}
	return resp.Body, nil
}

// finish 的失败只影响源保护期限，不能触发重新下载或重放用户命令。
func (c client) finish(t delivery.Ticket) {
	for i := 1; i <= 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		body, e := c.request(ctx, "finish", delivery.Request{ID: t.ID}, t.Token)
		if e == nil {
			e = body.Close()
		}
		cancel()
		if e == nil {
			return
		}
		slog.Warn("交付关闭未确认", "id", t.ID, "attempt", i)
		if i < 3 {
			time.Sleep(time.Duration(i) * 100 * time.Millisecond)
		}
	}
}

func (c client) sources(ctx context.Context, t delivery.Ticket, s *rt.Spec) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	body, e := c.request(ctx, "manifest", delivery.Request{ID: t.ID}, t.Token)
	if e != nil {
		return e
	}
	defer body.Close()
	const limit = 8 << 20
	b, e := io.ReadAll(io.LimitReader(body, limit+1))
	if e != nil || len(b) > limit || !utf8.Valid(b) {
		return refused
	}
	// 区分缺失的 size 和合法空文件。
	var reply struct {
		Entries []struct {
			File string `json:"file_id"`
			Path string `json:"path"`
			Size *int64 `json:"size"`
			SHA  string `json:"sha256"`
		} `json:"entries"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&reply) != nil || dec.Decode(new(any)) != io.EOF || len(reply.Entries) == 0 || len(reply.Entries) > 2000 {
		return refused
	}
	var paths inputpath.Paths
	var total int64
	for _, entry := range reply.Entries {
		parts := strings.SplitN(entry.Path, "/", 3)
		if _, ok := paths.Add(entry.Path); !ok || len(parts) != 3 || !delivery.UUID(parts[1]) || !delivery.UUID(entry.File) || !delivery.ValidSHA(entry.SHA) || entry.Size == nil || *entry.Size < 0 {
			return refused
		}
		if *entry.Size > c.runBytes-total {
			return rt.ErrBudget
		}
		total += *entry.Size
		switch parts[0] {
		case "files", "datasets":
			if strings.Contains(parts[2], "/") || parts[0] == "files" && parts[1] != entry.File {
				return refused
			}
		case "models":
		default:
			return refused
		}
	}
	s.Inputs = make(map[string]rt.Source, len(reply.Entries))
	for _, entry := range reply.Entries {
		s.Inputs[entry.Path] = rt.Source{Size: *entry.Size, SHA256: entry.SHA, Open: func(ctx context.Context) (io.ReadCloser, error) {
			return c.request(ctx, "file", delivery.Request{ID: t.ID, File: entry.File}, t.Token)
		}}
	}
	return nil
}
