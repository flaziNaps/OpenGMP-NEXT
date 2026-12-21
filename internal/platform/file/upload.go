package file

import (
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

var errUploadTimeout = errors.New("upload_timeout")

const overhead = 64 << 10

// budget 在遇到文件头之前单独限制前导和头部，结束时再按实际文件大小核对总开销。
type budget struct {
	src    io.Reader
	n, max int64
}

func (b *budget) Read(p []byte) (int, error) {
	if b.n >= b.max {
		return 0, errSize
	}
	n, err := b.src.Read(p[:min(int64(len(p)), b.max-b.n)])
	b.n += int64(n)
	return n, err
}

type contentReader struct {
	src      io.Reader
	n, limit int64
}

func (r *contentReader) Read(p []byte) (int, error) {
	// 额外探测一个字节，不能将超出的输入截断成合法 EOF。
	n, err := r.src.Read(p[:min(int64(len(p)), r.limit-r.n+1)])
	r.n += int64(n)
	if r.n > r.limit || errors.Is(err, errSize) {
		return 0, errSize
	}
	if err != nil && err != io.EOF {
		return 0, errInvalid
	}
	return n, err
}

func uploadLimit(r *http.Request, maxSize int64) (int64, error) {
	v := r.Header.Values("X-File-Size")
	if len(v) != 1 {
		return 0, errInvalid
	}
	n, err := strconv.ParseUint(v[0], 10, 63)
	if err != nil {
		return 0, errInvalid
	}
	limit := int64(n)
	if limit > maxSize || r.ContentLength > limit+overhead {
		return 0, errSize
	}
	return limit, nil
}

func parseUpload(r *http.Request, limit int64) (upload, error) {
	var u upload
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q) > 0 && (len(q) != 1 || len(q["name"]) != 1) {
		return u, errInvalid
	}
	u.limit = limit
	typ, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	boundary := params["boundary"]
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || typ != "multipart/form-data" || multipart.NewWriter(io.Discard).SetBoundary(boundary) != nil {
		return u, errInvalid
	}
	body := &budget{src: r.Body, max: overhead}
	m := multipart.NewReader(body, boundary)
	part, err := m.NextRawPart()
	if errors.Is(err, errSize) {
		return u, errSize
	}
	if err != nil || len(part.Header.Values("Content-Disposition")) != 1 || len(part.Header.Values("Content-Type")) > 1 || len(part.Header.Values("Content-Transfer-Encoding")) != 0 {
		return u, errInvalid
	}
	// Part.FileName 会截掉目录前缀，直接校验原始参数以拒绝路径。
	kind, args, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	if err != nil || kind != "form-data" || args["name"] != "file" || len(args) != 2 {
		return u, errInvalid
	}
	u.original = args["filename"]
	u.name = u.original
	if q.Has("name") {
		u.name = q.Get("name")
	}
	u.media = "application/octet-stream"
	if raw := part.Header.Get("Content-Type"); raw != "" {
		media, _, e := mime.ParseMediaType(raw)
		if e != nil || len(media) > 255 {
			return u, errInvalid
		}
		u.media = media
	}
	body.max = u.limit + overhead
	content := &contentReader{src: part, limit: u.limit}
	u.src = content
	u.complete = func() error {
		if _, e := m.NextRawPart(); e != io.EOF {
			return errInvalid
		}
		// 读取有界尾声直到 HTTP EOF，捕获截断的传输和超额的非文件数据。
		body.max = content.n + overhead
		if body.n > body.max {
			return errSize
		}
		if _, e := io.Copy(io.Discard, body); e != nil {
			if !errors.Is(e, errSize) {
				return errInvalid
			}
			var probe [1]byte
			if n, last := r.Body.Read(probe[:]); n != 0 || last != io.EOF {
				return errSize
			}
		}
		if content.n != limit {
			return errInvalid
		}
		return nil
	}
	return u, nil
}

func (s *Service) post(c *gin.Context, owner string) error {
	ctx, cancel := context.WithTimeout(c.Request.Context(), s.cfg.Timeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	ctl := http.NewResponseController(c.Writer)
	// 覆盖 Platform 普通请求的短期限，读超时后仍保留响应和补偿时间。
	if ctl.SetReadDeadline(deadline) != nil || ctl.SetWriteDeadline(deadline.Add(15*time.Second)) != nil {
		return errUnavailable
	}
	f, err := s.receive(ctx, c.Request, owner)
	if err == nil {
		c.JSON(http.StatusCreated, f)
		return nil
	}
	// 提前拒绝时禁止 HTTP/1 自动排空未发送完的请求体，避免拒绝响应被慢客户端阻塞。
	if c.Request.ProtoMajor == 1 {
		c.Header("Connection", "close")
		_ = ctl.SetReadDeadline(time.Now())
	}
	var ne net.Error
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout() || !time.Now().Before(deadline) {
		return errUploadTimeout
	}
	return err
}

func (s *Service) receive(ctx context.Context, r *http.Request, owner string) (record, error) {
	limit, err := uploadLimit(r, s.cfg.MaxSize)
	if err != nil {
		return record{}, err
	}
	// 在阻塞读取首个 part 前计入进程限额，避免未发送文件头的连接绕过并发限制。
	release, err := s.admit(owner, limit)
	if err != nil {
		return record{}, err
	}
	defer release()
	u, err := parseUpload(r, limit)
	if err != nil {
		return record{}, err
	}
	return s.upload(ctx, owner, u)
}
