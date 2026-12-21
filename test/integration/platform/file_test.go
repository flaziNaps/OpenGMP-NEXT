package platform_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/file"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/storage"
)

type fileFixture struct {
	db          *pgxpool.Pool
	objects     *faultStore
	service     *file.Service
	cfg         config.File
	app         testApp
	client      *http.Client
	headers     http.Header
	base, owner string
	reloadData  func(*testing.T)
}

type faultStore struct {
	*storage.Local
	failDeleteOnce          bool
	putErr, deleteErr       error
	free                    int64
	readStarted, resumeRead chan struct{}
}

func (o *faultStore) Available() (int64, error) {
	if o.free != 0 {
		return o.free, nil
	}
	return o.Local.Available()
}
func (o *faultStore) Delete(ctx context.Context, k string) error {
	if o.failDeleteOnce {
		o.failDeleteOnce = false
		return storage.ErrUncertain
	}
	if o.deleteErr != nil {
		return o.deleteErr
	}
	return o.Local.Delete(ctx, k)
}
func (o *faultStore) Put(ctx context.Context, k string, r io.Reader) (storage.Result, error) {
	if o.putErr == io.ErrClosedPipe {
		return storage.Result{}, o.putErr
	}
	if o.putErr == storage.ErrExists {
		if _, err := o.Local.Put(ctx, k, strings.NewReader("original")); err != nil {
			return storage.Result{}, err
		}
	}
	res, err := o.Local.Put(ctx, k, r)
	if err == nil {
		err = o.putErr
	}
	return res, err
}

func checkFile(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func filesApp(t *testing.T, change func(*config.File)) *fileFixture {
	t.Helper()
	db, rdb := infrastructure(t)
	cfg := config.File{Root: t.TempDir() + "/objects", MaxSize: 8, Quota: 16, Timeout: 5 * time.Second, Global: 8, PerUser: 2}
	if change != nil {
		change(&cfg)
	}
	o, err := storage.NewLocal(cfg.Root)
	checkFile(t, err)
	t.Cleanup(func() { o.Close() })
	store := &faultStore{Local: o}
	service, err := file.New(t.Context(), db, store, cfg, slog.Default())
	checkFile(t, err)
	portal := mockPortal(t)
	app := startAppWithPortal(t, db, rdb, portal, 999, true, service)
	c := browser(t)
	owner, h := loginProjectUser(t, app, c, "project-user-a")
	f := &fileFixture{db, store, service, cfg, app, c, h, app.server.URL + "/api/v1/files", owner, nil}
	f.reloadData = func(t *testing.T) {
		f.app = startAppWithPortal(t, db, rdb, portal, 999, true, service)
		f.base = f.app.server.URL + "/api/v1/files"
		f.client = browser(t)
		f.owner, f.headers = loginProjectUser(t, f.app, f.client, "project-user-a")
	}
	return f
}

func formFile(name, body, extra string) (string, string) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	p, _ := w.CreateFormFile("file", name)
	io.WriteString(p, body)
	if extra == "file" {
		w.CreateFormFile("file", "extra")
	} else if extra != "" {
		w.WriteField(extra, "x")
	}
	w.Close()
	return w.FormDataContentType(), buf.String()
}

func (f *fileFixture) send(t *testing.T, method, path, body string, status int) response {
	return sendProject(t, f.client, method, f.base+path, f.headers, body, status)
}

func (f *fileFixture) post(t *testing.T, name, body, extra, size string, status int) response {
	t.Helper()
	typ, data := formFile(name, body, extra)
	if extra == "cut" {
		data = data[:len(data)/2]
	}
	h := f.headers.Clone()
	h.Set("Content-Type", typ)
	if size == "" {
		size = strconv.Itoa(len(body))
	}
	if size != "missing" {
		h.Set("X-File-Size", size)
	}
	r, err := projectRequest(f.client, "POST", f.base, h, data)
	checkFile(t, err)
	requireStatus(t, r, status)
	return r
}

type fileMeta struct {
	ID, Name, OriginalName, Status, SHA256 string
	SizeBytes                              int64
}

func meta(t *testing.T, r response) fileMeta {
	var m fileMeta
	checkFile(t, json.Unmarshal(r.body, &m))
	if m.ID == "" || m.Status != "READY" || bytes.Contains(bytes.ToLower(r.body), []byte("storage")) {
		t.Fatalf("bad metadata %s", r.body)
	}
	return m
}
func (f *fileFixture) usage(t *testing.T, used, reserved int64) {
	t.Helper()
	r := f.send(t, "GET", "/quota", "", 200)
	var u struct{ UsedBytes, ReservedBytes, QuotaBytes int64 }
	checkFile(t, json.Unmarshal(r.body, &u))
	if u.UsedBytes != used || u.ReservedBytes != reserved || u.QuotaBytes != f.cfg.Quota {
		t.Fatalf("usage %s want %d/%d", r.body, used, reserved)
	}
}

// TestFileLifecycle 验证私有文件、附件响应、单区间读取、分页和删除结算。
func TestFileLifecycle(t *testing.T) {
	f := filesApp(t, nil)
	f.usage(t, 0, 0)
	data := "a\x00cdefgh"
	a := meta(t, f.post(t, "样本.dat", data, "", "8", 201))
	if a.SizeBytes != 8 || a.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(data))) || a.Name != "样本.dat" {
		t.Fatal(a)
	}
	path := "/" + a.ID
	if meta(t, f.send(t, "GET", path, "", 200)) != a {
		t.Fatal("detail")
	}
	b := meta(t, f.send(t, "PATCH", path, `{"name":"更名.bin"}`, 200))
	if b.Name != "更名.bin" || b.OriginalName != a.Name || b.SHA256 != a.SHA256 {
		t.Fatal(b)
	}
	empty := meta(t, f.post(t, "empty", "", "", "0", 201))
	f.usage(t, 8, 0)
	r := f.send(t, "GET", "?limit=1&offset=1", "", 200)
	var p struct {
		Items []fileMeta
		Total int
	}
	checkFile(t, json.Unmarshal(r.body, &p))
	if p.Total != 2 || len(p.Items) != 1 || p.Items[0].ID != a.ID {
		t.Fatal(p)
	}
	for _, q := range []string{"?limit=101", "?offset=-1", "?limit=1&limit=2", "?owner_id=x", "/bad"} {
		f.send(t, "GET", q, "", 400)
	}
	content := path + "/content"
	for _, tc := range []struct {
		value, expected, cr string
		code                int
	}{
		{"", data, "", 200}, {"bytes=2-4", "cde", "bytes 2-4/8", 206}, {"bytes=5-", "fgh", "bytes 5-7/8", 206}, {"bytes=-2", "gh", "bytes 6-7/8", 206}, {"bytes=7-99", "h", "bytes 7-7/8", 206}, {"bytes=8-", "", "bytes */8", 416}, {"bytes=x-y", "", "bytes */8", 416}, {"bytes=5-4", "", "bytes */8", 416}, {"bytes=0-1,3-4", data, "", 200},
	} {
		f.headers.Set("Range", tc.value)
		r = f.send(t, "GET", content, "", tc.code)
		if string(r.body) != tc.expected || r.header.Get("Content-Range") != tc.cr || r.header.Get("Content-Length") != strconv.Itoa(len(tc.expected)) || r.header.Get("Accept-Ranges") != "bytes" {
			t.Fatal(tc, r.header)
		}
	}
	f.headers.Set("Range", "bytes=0-")
	f.send(t, "GET", "/"+empty.ID+"/content", "", 416)
	r = f.send(t, "HEAD", content, "", 200)
	if len(r.body) != 0 || r.header.Get("Content-Length") != "8" || !strings.Contains(r.header.Get("Content-Disposition"), "filename*=") || r.header.Get("Cache-Control") != "no-store" {
		t.Fatal(r.header)
	}
	other := browser(t)
	_, h := loginProjectUser(t, f.app, other, "project-user-b")
	for _, m := range []string{"GET", "PATCH", "DELETE", "HEAD"} {
		url := f.base + path
		body := ""
		if m == "PATCH" {
			body = `{"name":"x"}`
		}
		if m == "HEAD" {
			url += "/content"
		}
		sendProject(t, other, m, url, h, body, 404)
	}
	sendProject(t, other, "GET", f.base+content, h, "", 404)
	h.Set("Range", "bytes=-2")
	sendProject(t, other, "GET", f.base+content, h, "", 404)
	sendProject(t, noRedirect(), "GET", f.base+content, nil, "", 401)
	f.send(t, "DELETE", path, "", 204)
	f.send(t, "DELETE", path, "", 404)
	f.send(t, "GET", content, "", 404)
	f.send(t, "PATCH", path, `{"name":"new"}`, 404)
	f.usage(t, 0, 0)
}

// TestFileLimits 覆盖流式边界、异常尾部、名称及认证检查。
func TestFileLimits(t *testing.T) {
	f := filesApp(t, nil)
	for _, key := range []string{"Origin", csrfHeader} {
		h := f.headers.Clone()
		h.Set(key, "bad")
		h.Set("X-File-Size", "0")
		sendProject(t, f.client, "POST", f.base, h, "", 403)
	}
	for _, n := range []string{"../bad", "a\\b", "a\x01b", "a\r\nX: bad", strings.Repeat("长", 256)} {
		f.post(t, n, "x", "", "", 400)
	}
	f.post(t, "a", "x", "", "-1", 400)
	f.post(t, "a", "x", "", "9", 413)
	f.post(t, "a", "123456789", "", "", 413)
	f.post(t, "a", "1234", "", "3", 413)
	for _, extra := range []string{"file", "other", "cut"} {
		f.post(t, "a", "x", extra, "", 400)
	}
	for _, v := range []string{"missing", "1.0", "+1", "9223372036854775808", "2"} {
		expectProjectError(t, f.post(t, "a", "x", "", v, 400), "invalid_file_request")
	}
	bad := f.headers.Clone()
	bad.Set("X-File-Size", "1")
	sendProject(t, f.client, "POST", f.base, bad, "bad", 400)
	typ, data := formFile("a", "x", "")
	h := f.headers.Clone()
	h.Set("Content-Type", typ)
	h.Add("X-File-Size", "4")
	h.Add("X-File-Size", "5")
	r, err := projectRequest(f.client, "POST", f.base, h, data)
	checkFile(t, err)
	requireStatus(t, r, 400)
	h.Set("X-File-Size", "1")
	r, err = projectRequest(f.client, "POST", f.base, h, data+strings.Repeat("x", 65536))
	checkFile(t, err)
	requireStatus(t, r, 413)
	// 未知总长度时也必须读完尾声，且不能把声明值当成截断点。
	for _, tc := range []struct {
		size, tail string
		want       int
	}{{"1", strings.Repeat("x", 65536), 413}, {"0", "", 413}, {"2", "", 400}} {
		req, e := http.NewRequest("POST", f.base, io.NopCloser(strings.NewReader(data+tc.tail)))
		checkFile(t, e)
		req.Header = h.Clone()
		req.Header.Set("X-File-Size", tc.size)
		resp, e := f.client.Do(req)
		checkFile(t, e)
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("chunked status %d want %d", resp.StatusCode, tc.want)
		}
	}
	f.usage(t, 0, 0)
	f.assertDB(t, "SELECT NOT EXISTS(SELECT FROM files WHERE status<>'FAILED' OR reserved_bytes<>0)")
	a := meta(t, f.post(t, "a", "x", "", "", 201))
	for _, body := range []string{`{"name":"a","name":"b"}`, `{"name":"a\r\nb"}`, `{"owner_id":"b"}`} {
		f.send(t, "PATCH", "/"+a.ID, body, 400)
	}
	f.usage(t, 1, 0)
	f.service.StopUploads()
	f.post(t, "x", "x", "", "", 503)
}

// TestFileConcurrentQuota 使用独立 HTTP 请求竞争第一次容量登记。
func TestFileConcurrentQuota(t *testing.T) {
	f := filesApp(t, func(c *config.File) { c.PerUser = 8; c.Quota = 8 })
	var wg sync.WaitGroup
	start := make(chan struct{})
	codes := make(chan int, 8)
	for range 8 {
		wg.Go(func() {
			typ, data := formFile("a", "abcd", "")
			h := f.headers.Clone()
			h.Set("Content-Type", typ)
			h.Set("X-File-Size", "4")
			<-start
			r, err := projectRequest(f.client, "POST", f.base, h, data)
			if err != nil {
				t.Error(err)
			}
			codes <- r.status
		})
	}
	close(start)
	wg.Wait()
	close(codes)
	var ok int
	for code := range codes {
		if code == 201 {
			ok++
		} else if code != 409 {
			t.Error(code)
		}
	}
	if ok != 2 {
		t.Fatal(ok)
	}
	f.usage(t, 8, 0)
}

// TestFileStreaming 使用显式开关运行大文件往返，避免日常测试写入大量数据。
func TestFileStreaming(t *testing.T) {
	if os.Getenv("TEST_FILE_LARGE") == "" {
		t.Skip("set TEST_FILE_LARGE=1")
	}
	const size = 800000000
	defer measureRSS(t, size, 0)()
	f := filesApp(t, func(c *config.File) { c.MaxSize = size; c.Quota = size; c.Timeout = time.Minute * 3 })
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	started := time.Now()
	r, w := io.Pipe()
	m := multipart.NewWriter(w)
	req, err := http.NewRequest("POST", f.base, r)
	checkFile(t, err)
	req.Header = f.headers.Clone()
	req.Header.Set("Content-Type", m.FormDataContentType())
	req.Header.Set("X-File-Size", fmt.Sprint(size))
	go func() {
		part, e := m.CreateFormFile("file", "large")
		if e == nil {
			_, e = io.CopyN(part, zeroReader{}, size)
		}
		w.CloseWithError(errors.Join(e, m.Close()))
	}()
	resp, err := f.client.Do(req)
	checkFile(t, err)
	defer resp.Body.Close()
	var item fileMeta
	checkFile(t, json.NewDecoder(resp.Body).Decode(&item))
	if resp.StatusCode != 201 || item.SizeBytes != size {
		t.Fatal(resp.StatusCode, item)
	}
	url := f.base + "/" + item.ID + "/content"
	resp, err = f.client.Get(url)
	checkFile(t, err)
	hash := sha256.New()
	n, err := io.Copy(hash, resp.Body)
	checkFile(t, errors.Join(err, resp.Body.Close()))
	if n != size || fmt.Sprintf("%x", hash.Sum(nil)) != item.SHA256 {
		t.Fatal(n)
	}
	f.headers.Set("Range", "bytes=-4096")
	if len(f.send(t, "GET", "/"+item.ID+"/content", "", 206).body) != 4096 {
		t.Fatal("range")
	}
	runtime.ReadMemStats(&after)
	t.Logf("%d bytes round trip %v process total allocations %d bytes", n, time.Since(started), after.TotalAlloc-before.TotalAlloc)
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }
