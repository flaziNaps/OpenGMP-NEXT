// Package httpapi 提供平台用户接口的通用请求校验和错误输出。
package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
)

// Errors 使用平台日志记录脱敏的请求失败信息。
type Errors struct{ Log *slog.Logger }

// Fail 返回固定错误码，日志只记录路由和状态等信息，避免把授权码等查询参数写入日志。
func (h Errors) Fail(c *gin.Context, status int, code string) {
	if status >= 400 && (status != http.StatusUnauthorized || c.FullPath() == config.CallbackPath) {
		h.Log.Warn("request rejected", "route", c.FullPath(), "status", status, "code", code)
	}
	c.AbortWithStatusJSON(status, gin.H{"error": code})
}

// DatabaseFailure 区分数据库连接故障和查询执行异常，让调用方知道故障类型。
func (h Errors) DatabaseFailure(c *gin.Context, err error) {
	var connection *net.OpError
	var serverError *pgconn.PgError
	offline := errors.As(err, &serverError) &&
		(strings.HasPrefix(serverError.Code, "08") || serverError.Code == "57P01" || serverError.Code == "57P03")
	if offline || errors.As(err, &connection) || errors.Is(err, context.DeadlineExceeded) {
		h.Fail(c, http.StatusServiceUnavailable, "database_unavailable")
		return
	}
	h.Fail(c, http.StatusInternalServerError, "database_error")
}
