// Package project 负责 Platform 内部的私人科研项目。
package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maxNameLength        = 128
	maxDescriptionLength = 4096
	// 为使用 JSON Unicode 转义表示的合法字段保留足够的字节数。
	maxRequestBytes = 64 << 10
	defaultLimit    = 20
	maxLimit        = 100
)

var (
	// ErrInvalidRequest 表示请求体格式、字段名称或字段类型无效。
	ErrInvalidRequest = errors.New("invalid project request body")
	// ErrInvalidParameters 表示项目字段值、项目编号或分页参数无效。
	ErrInvalidParameters = errors.New("invalid project parameters")
)

type handler struct {
	repo repository
}

// Register 挂载项目路由。wrap 提供认证后的本地用户 UUID 和平台错误处理。
func Register(group *gin.RouterGroup, pool *pgxpool.Pool, wrap func(func(*gin.Context, string) error) gin.HandlerFunc) {
	h := handler{repo: repository{pool: pool}}
	group.POST("", wrap(h.create))
	group.GET("", wrap(h.list))
	group.GET("/:id", wrap(h.detail))
	group.PATCH("/:id", wrap(h.update))
	group.DELETE("/:id", wrap(h.delete))
}

// Ready 检查项目迁移所需的表和字段。
func Ready(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, "SELECT id, owner_id, name, description, type, created_at, updated_at, deleted_at FROM projects LIMIT 0")
	return err
}

func (h handler) create(c *gin.Context, ownerID string) error {
	fields := map[string]*string{"name": nil, "description": nil, "type": nil}
	if err := decodeFields(c, fields); err != nil {
		return err
	}
	name, description, projectType := fields["name"], fields["description"], fields["type"]
	if !validateFields(name, description) || name == nil || projectType == nil || !validType(*projectType) {
		return ErrInvalidParameters
	}
	desc := ""
	if description != nil {
		desc = *description
	}
	p, err := h.repo.create(c.Request.Context(), ownerID, *name, desc, *projectType)
	if err == nil {
		c.JSON(http.StatusCreated, p)
	}
	return err
}

func (h handler) list(c *gin.Context, ownerID string) error {
	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		return ErrInvalidParameters
	}
	limit, offset := int64(defaultLimit), int64(0)
	var projectType *string
	for key, values := range query {
		if len(values) != 1 {
			return ErrInvalidParameters
		}
		value := values[0]
		switch key {
		case "limit":
			limit, err = strconv.ParseInt(value, 10, 64)
			if err != nil || limit < 1 || limit > maxLimit {
				return ErrInvalidParameters
			}
		case "offset":
			offset, err = strconv.ParseInt(value, 10, 64)
			if err != nil || offset < 0 {
				return ErrInvalidParameters
			}
		case "type":
			if !validType(value) {
				return ErrInvalidParameters
			}
			projectType = &value
		default:
			return ErrInvalidParameters
		}
	}
	result, err := h.repo.list(c.Request.Context(), ownerID, projectType, int(limit), offset)
	if err == nil {
		c.JSON(http.StatusOK, result)
	}
	return err
}

func (h handler) detail(c *gin.Context, ownerID string) error {
	id, err := parseID(c.Param("id"))
	if err != nil {
		return err
	}
	p, err := h.repo.find(c.Request.Context(), ownerID, id)
	if err == nil {
		c.JSON(http.StatusOK, p)
	}
	return err
}

func (h handler) update(c *gin.Context, ownerID string) error {
	id, err := parseID(c.Param("id"))
	if err != nil {
		return err
	}
	// 使用独立的字段白名单，避免将项目类型等创建字段开放给更新接口。
	fields := map[string]*string{"name": nil, "description": nil}
	if err := decodeFields(c, fields); err != nil {
		return err
	}
	name, description := fields["name"], fields["description"]
	if (name == nil && description == nil) || !validateFields(name, description) {
		return ErrInvalidParameters
	}
	p, err := h.repo.update(c.Request.Context(), ownerID, id, name, description)
	if err == nil {
		c.JSON(http.StatusOK, p)
	}
	return err
}

func (h handler) delete(c *gin.Context, ownerID string) error {
	id, err := parseID(c.Param("id"))
	if err != nil {
		return err
	}
	if err := h.repo.delete(c.Request.Context(), ownerID, id); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

// decodeFields 按白名单解析单个 JSON 对象，并拒绝重复字段。
// 缺省字段保留 nil。已提供的字段必须是字符串，可以显式提供空字符串。
func decodeFields(c *gin.Context, fields map[string]*string) error {
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxRequestBytes))
	if err != nil || !utf8.Valid(body) {
		return ErrInvalidRequest
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return ErrInvalidRequest
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return ErrInvalidRequest
		}
		name, _ := key.(string)
		existing, allowed := fields[name]
		var value *string
		if !allowed || existing != nil || decoder.Decode(&value) != nil || value == nil || strings.ContainsRune(*value, 0) {
			return ErrInvalidRequest
		}
		fields[name] = value
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return ErrInvalidRequest
	}
	if _, err := decoder.Token(); err != io.EOF {
		return ErrInvalidRequest
	}
	return nil
}

// validateFields 去除名称的首尾空白，并以 Unicode 字符数校验已提供的字段。
func validateFields(name, description *string) bool {
	if name != nil {
		*name = strings.TrimSpace(*name)
		if *name == "" || utf8.RuneCountInString(*name) > maxNameLength {
			return false
		}
	}
	return description == nil || utf8.RuneCountInString(*description) <= maxDescriptionLength
}

func validType(value string) bool {
	return value == "harness" || value == "gee"
}

func parseID(value string) (pgtype.UUID, error) {
	var id pgtype.UUID
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' || id.Scan(value) != nil {
		return id, ErrInvalidParameters
	}
	return id, nil
}
