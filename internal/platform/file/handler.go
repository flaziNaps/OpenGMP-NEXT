package file

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/httpapi"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/storage"
)

// RegisterRecovery 在已启用管理员角色及写保护的路由组挂载单项恢复。
func (s *Service) RegisterRecovery(g *gin.RouterGroup, user func(*gin.Context) string) {
	g.POST("/:id/recover", func(c *gin.Context) {
		id := c.Param("id")
		if !httpapi.UUID(id) || c.Request.ContentLength != 0 || c.Request.URL.RawQuery != "" {
			reject(c, errInvalid)
			return
		}
		if err := s.recoverOne(c.Request.Context(), user(c), id); err != nil {
			reject(c, err)
			return
		}
		c.Status(204)
	})
}

// Register 挂载私有文件路由，调用方须先执行认证及写请求防伪校验。
func (s *Service) Register(g *gin.RouterGroup, user func(*gin.Context) string) {
	wrap := func(fn func(*gin.Context, string) error) gin.HandlerFunc {
		return func(c *gin.Context) {
			owner := user(c)
			if owner == "" {
				c.AbortWithStatusJSON(401, gin.H{"error": "authentication_required"})
				return
			}
			if id := c.Param("id"); id != "" {
				if !httpapi.UUID(id) {
					reject(c, errInvalid)
					return
				}
			}
			if err := fn(c, owner); err != nil && !c.Writer.Written() {
				reject(c, err)
			}
		}
	}
	g.POST("", wrap(s.post))
	g.GET("", wrap(s.list))
	g.GET("/quota", wrap(func(c *gin.Context, owner string) error {
		u, err := s.repo.quota(c.Request.Context(), owner, s.cfg.Quota)
		return respond(c, u, err)
	}))
	g.GET("/:id", wrap(func(c *gin.Context, owner string) error {
		f, err := s.repo.find(c.Request.Context(), owner, c.Param("id"))
		return respond(c, f, err)
	}))
	g.PATCH("/:id", wrap(s.patch))
	g.DELETE("/:id", wrap(func(c *gin.Context, owner string) error {
		if err := s.remove(c.Request.Context(), owner, c.Param("id")); err != nil {
			return err
		}
		c.Status(204)
		return nil
	}))
	g.GET("/:id/content", wrap(s.download))
	g.HEAD("/:id/content", wrap(s.download))
}

func respond(c *gin.Context, v any, err error) error {
	if err == nil {
		c.JSON(200, v)
	}
	return err
}

func reject(c *gin.Context, err error) {
	// 提前拒绝上传时，服务端设置读期限也可能取消上下文，仍须返回业务错误。
	if c.Writer.Written() {
		return
	}
	status, code := 503, errUnavailable.Error()
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		status, code = 404, "file_not_found"
	case errors.Is(err, errIsolated):
		status, code = 500, errIO.Error()
	case errors.Is(err, storage.ErrUnverified):
		status, code = 409, errConflict.Error()
	case errors.Is(err, errUploadTimeout):
		status, code = 408, "upload_timeout"
	default:
		for target, n := range map[error]int{errInvalid: 400, errQuota: 409, errReferenced: 409, errDeleting: 409, errConflict: 409, errSize: 413, errBusy: 429, errSpace: 507, errIO: 500, errConfirm: 503} {
			if errors.Is(err, target) {
				status, code = n, target.Error()
				break
			}
		}
	}
	c.AbortWithStatusJSON(status, gin.H{"error": code})
}

func (s *Service) list(c *gin.Context, owner string) error {
	limit, offset, _, ok := httpapi.Page(c.Request.URL.RawQuery, "")
	if !ok {
		return errInvalid
	}
	p, err := s.repo.list(c.Request.Context(), owner, limit, offset)
	return respond(c, p, err)
}

func (s *Service) patch(c *gin.Context, owner string) error {
	data, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	if err != nil {
		return errInvalid
	}
	var name string
	_, err = httpapi.Object(data, errInvalid, func(d *json.Decoder, key string) error {
		if key != "name" || d.Decode(&name) != nil {
			return errInvalid
		}
		return nil
	})
	if err != nil || !ValidName(name) {
		return errInvalid
	}
	f, err := s.repo.rename(c.Request.Context(), owner, c.Param("id"), name)
	return respond(c, f, err)
}

// 区间解析仅接受十进制非负数。未知单位和多区间按完整 GET 处理。
func byteRange(raw string, size int64) (start, length int64, status int) {
	unit, spec, ok := strings.Cut(raw, "=")
	if raw == "" || strings.Contains(raw, ",") || ok && !strings.EqualFold(unit, "bytes") {
		return 0, size, 200
	}
	a, b, split := strings.Cut(spec, "-")
	if !ok || !split || size == 0 {
		return 0, 0, 416
	}
	parse := func(v string) (int64, bool) {
		n, e := strconv.ParseUint(v, 10, 63)
		return int64(n), e == nil
	}
	if a == "" {
		n, valid := parse(b)
		if !valid || n == 0 {
			return 0, 0, 416
		}
		n = min(size, n)
		return size - n, n, 206
	}
	lo, valid := parse(a)
	if !valid || lo >= size {
		return 0, 0, 416
	}
	hi := size - 1
	if b != "" {
		end, valid := parse(b)
		if !valid || end < lo {
			return 0, 0, 416
		}
		hi = min(hi, end)
	}
	return lo, hi - lo + 1, 206
}

func (s *Service) download(c *gin.Context, owner string) error {
	f, r, err := s.open(c.Request.Context(), owner, c.Param("id"))
	if err != nil {
		return err
	}
	defer r.Close()
	var raw string
	if c.Request.Method == "GET" && c.GetHeader("If-Range") == "" {
		raw = strings.Join(c.Request.Header.Values("Range"), ",")
	}
	start, n, status := byteRange(raw, f.Size)
	num := func(n int64) string { return strconv.FormatInt(n, 10) }
	c.Header("Accept-Ranges", "bytes")
	if status == 416 {
		c.Header("Content-Range", "bytes */"+num(f.Size))
		c.Header("Content-Length", "0")
		c.Status(status)
		return nil
	}
	if _, err = r.Seek(start, io.SeekStart); err != nil {
		return errIO
	}
	if status == 206 {
		c.Header("Content-Range", "bytes "+num(start)+"-"+num(start+n-1)+"/"+num(f.Size))
	}
	c.Header("Content-Length", num(n))
	c.Header("Content-Type", "application/octet-stream")
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
	c.Status(status)
	if c.Request.Method == "HEAD" {
		return nil
	}
	// 大文件不受普通响应的总写期限约束，仍为每块写入保留空闲超时。
	ctl := http.NewResponseController(c.Writer)
	buf := make([]byte, 64<<10)
	for n > 0 {
		if err = ctl.SetWriteDeadline(time.Now().Add(30 * time.Second)); err != nil {
			break
		}
		var count int
		count, err = io.ReadFull(r, buf[:min(n, int64(len(buf)))])
		if err != nil {
			break
		}
		if _, err = c.Writer.Write(buf[:count]); err != nil {
			break
		}
		n -= int64(count)
	}
	if err != nil {
		s.log.Warn("下载中断", "id", f.ID)
	}
	return nil
}
