// Package auth 负责门户登录、平台会话及 HTTP 请求的身份校验。
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/oauth2"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/data"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/file"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/model"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/project"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/user"
)

const loginPath = "/api/v1/auth/login"
const mePath = "/api/v1/users/me"
const csrfHeader = "X-CSRF-Token"
const callbackCookiePrefix = "ogmp_oidc_"

// handler 汇集处理请求时需要的配置、门户客户端、数据存储和日志。
type handler struct {
	cfg   config.Config
	oidc  *Client
	users *user.Service
	repo  *user.Repository
	pool  *pgxpool.Pool
	redis *redis.Client
	log   *slog.Logger
}

// Router 注册 Platform 的 HTTP 路由，并统一校验受保护请求的身份。
// 认证和项目路由共用传入的 PostgreSQL 连接池。
func Router(cfg config.Config, client *Client, pool *pgxpool.Pool, rdb *redis.Client, logger *slog.Logger) *gin.Engine {
	repo := user.NewRepository(pool)
	h := &handler{cfg: cfg, oidc: client, users: user.NewService(repo), repo: repo, pool: pool, redis: rdb, log: logger}
	router := gin.New()
	// 限流使用直接连接的来源地址，防止有人伪造请求头来冒充其他来源。
	_ = router.SetTrustedProxies(nil)
	router.Use(func(c *gin.Context) {
		// 告诉浏览器不要缓存认证响应，也不要把当前页面地址作为来源转发。
		c.Header("Cache-Control", "no-store")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("X-Content-Type-Options", "nosniff")
		// 遇到程序内部异常时，给客户端返回统一错误。
		defer func() {
			if recover() != nil && !c.Writer.Written() {
				h.fail(c, http.StatusInternalServerError, "internal_error")
			}
		}()
		c.Next()
	}, h.authenticate)
	router.GET(loginPath, h.login)
	router.GET(config.CallbackPath, h.callback)
	router.GET(mePath, h.me)
	router.POST("/api/v1/auth/logout", h.logout)
	project.Register(router.Group("/api/v1/projects"), pool, h.projectEndpoint)
	data.Register(router.Group("/api/v1"), pool, cfg.Data, CurrentUserID, h.databaseFailure)
	model.Register(router.Group("/api/v1"), pool, cfg.Model, CurrentUserID, h.databaseFailure)
	router.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	router.GET("/readyz", h.ready)
	return router
}

// ready 检查 PostgreSQL 迁移和 Redis 是否可用，供部署工具判断能否开始分发流量。
func (h *handler) ready(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	if h.repo.Ready(ctx) != nil || project.Ready(ctx, h.pool) != nil ||
		model.Ready(ctx, h.pool) != nil || data.Ready(ctx, h.pool) != nil ||
		file.Ready(ctx, h.pool) != nil || h.redis.Ping(ctx).Err() != nil {
		h.fail(c, http.StatusServiceUnavailable, "not_ready")
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ready"})
}

// projectEndpoint 将已验证的本地用户编号和平台错误处理提供给项目模块。
func (h *handler) projectEndpoint(endpoint func(*gin.Context, string) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		u, ok := CurrentUser(c)
		if !ok {
			h.fail(c, http.StatusUnauthorized, "authentication_required")
			return
		}
		switch err := endpoint(c, u.ID); {
		case err == nil:
		case errors.Is(err, project.ErrInvalidRequest):
			h.fail(c, http.StatusBadRequest, "invalid_project_request")
		case errors.Is(err, project.ErrInvalidParameters):
			h.fail(c, http.StatusBadRequest, "invalid_project_parameters")
		case errors.Is(err, pgx.ErrNoRows):
			h.fail(c, http.StatusNotFound, "project_not_found")
		default:
			h.databaseFailure(c, err)
		}
	}
}

// login 创建一次临时登录记录，再请浏览器跳转到 OpenGMS。
func (h *handler) login(c *gin.Context) {
	ctx := c.Request.Context()
	host, _, _ := net.SplitHostPort(c.Request.RemoteAddr)
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.Unmap().String()
	}
	// 以直接连接的来源地址为单位，限制一分钟内发起登录的次数。
	count, err := countLogin.Run(ctx, h.redis, []string{"auth:oidc:login-rate:" + host}).Int64()
	if err != nil {
		h.fail(c, http.StatusServiceUnavailable, "session_store_unavailable")
		return
	}
	if count > h.cfg.LoginLimit {
		c.Header("Retry-After", "60")
		h.fail(c, http.StatusTooManyRequests, "login_rate_limited")
		return
	}
	// 创建三个独立的随机值。state 用来找回这次登录，Browser 绑定发起登录的浏览器，
	// Nonce 会在门户签发的身份令牌中返回，用来确认令牌属于这次登录。
	var state string
	var tx loginTransaction
	for _, dest := range []*string{&state, &tx.Browser, &tx.Nonce} {
		*dest, err = randomID()
		if err != nil {
			h.fail(c, http.StatusInternalServerError, "internal_error")
			return
		}
	}
	// 启用 PKCE 时，向门户发送由校验值计算出的摘要，原始校验值留到换码时提交。
	if h.oidc.pkce {
		tx.Verifier = oauth2.GenerateVerifier()
	}
	if err := saveJSON(ctx, h.redis, statePrefix+state, tx, h.cfg.StateTTL); err != nil {
		h.fail(c, http.StatusServiceUnavailable, "session_store_unavailable")
		return
	}
	// 临时 Cookie 只会发往回调路径，用来证明回来的浏览器就是发起登录的浏览器。
	h.cookie(c, callbackCookiePrefix+state, tx.Browser, config.CallbackPath, int(h.cfg.StateTTL.Seconds()))
	c.Redirect(http.StatusFound, h.oidc.authorizationURL(state, tx))
}

// callback 是门户完成授权后让浏览器访问的地址。校验通过后才会建立本地会话。
func (h *handler) callback(c *gin.Context) {
	query := c.Request.URL.Query()
	state, code, denied := query.Get("state"), query.Get("code"), query.Get("error")
	// 正常回调包含一个 state，另带一个授权码，或带一个授权错误。
	if !validID(state) || len(query["state"]) != 1 ||
		(denied == "" && (code == "" || len(query["code"]) != 1)) ||
		(denied != "" && (query.Has("code") || len(query["error"]) != 1)) {
		h.fail(c, http.StatusBadRequest, "invalid_callback")
		return
	}
	cookieName := callbackCookiePrefix + state
	browser, err := c.Cookie(cookieName)
	if err != nil || !validID(browser) {
		h.fail(c, http.StatusBadRequest, "invalid_login_transaction")
		return
	}
	ctx := c.Request.Context()
	// Redis 在一次操作中核对浏览器标识并删除记录，防止同一登录请求被重复使用。
	data, err := consumeTransaction.Run(ctx, h.redis, []string{statePrefix + state}, browser).Text()
	if errors.Is(err, redis.Nil) {
		h.fail(c, http.StatusBadRequest, "invalid_login_transaction")
		return
	}
	if err != nil {
		h.fail(c, http.StatusServiceUnavailable, "session_store_unavailable")
		return
	}
	h.cookie(c, cookieName, "", config.CallbackPath, -1)
	if denied != "" {
		switch denied {
		case "access_denied":
			h.fail(c, http.StatusBadRequest, "authorization_denied")
		case "temporarily_unavailable":
			h.fail(c, http.StatusServiceUnavailable, "portal_unavailable")
		default:
			h.fail(c, http.StatusBadGateway, "portal_authorization_failed")
		}
		return
	}
	var tx loginTransaction
	if err := json.Unmarshal([]byte(data), &tx); err != nil {
		h.fail(c, http.StatusInternalServerError, "internal_error")
		return
	}
	// 平台后端用授权码向门户换取并验证身份，再找到或创建对应的本地账号。
	identity, err := h.oidc.exchange(ctx, code, tx)
	if err != nil {
		h.portalFailure(c, err)
		return
	}
	u, err := h.users.SyncIdentity(ctx, identity)
	if err != nil {
		h.userFailure(c, err)
		return
	}
	h.establishSession(c, u)
}

// establishSession 保存新的登录会话。浏览器拿到的是一串随机编号，详细记录保存在 Redis。
func (h *handler) establishSession(c *gin.Context, u user.User) {
	ctx := c.Request.Context()
	id, err := randomID()
	if err != nil {
		h.fail(c, http.StatusInternalServerError, "internal_error")
		return
	}
	csrf, err := randomID()
	if err != nil {
		h.fail(c, http.StatusInternalServerError, "internal_error")
		return
	}
	now := time.Now()
	record := session{UserID: u.ID, AuthenticatedAt: now.Unix(), ExpiresAt: now.Add(h.cfg.SessionTTL).Unix(), CSRF: csrf}
	if err := saveJSON(ctx, h.redis, sessionPrefix+id, record, h.cfg.SessionTTL); err != nil {
		h.fail(c, http.StatusServiceUnavailable, "session_store_unavailable")
		return
	}
	// 只有后续检查全部成功才下发 Cookie。中途失败时尝试清理这条尚未交给浏览器的记录。
	published := false
	defer func() {
		if !published {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if h.redis.Del(cleanup, sessionPrefix+id).Err() != nil {
				h.log.Warn("unpublished session cleanup failed")
			}
		}
	}()
	// 同一浏览器重新登录时，删除它携带的旧会话，让旧编号失效。
	if previous, err := c.Cookie(h.cfg.CookieName); err == nil && validID(previous) {
		if h.redis.Del(ctx, sessionPrefix+previous).Err() != nil {
			h.fail(c, http.StatusServiceUnavailable, "session_store_unavailable")
			return
		}
	}
	// 发出新 Cookie 前，再核对本地账号仍可用，并写入最近登录时间。
	if err := h.users.RecordLogin(ctx, u.ID); err != nil {
		h.userFailure(c, err)
		return
	}
	published = true
	h.cookie(c, h.cfg.CookieName, id, "/", int(h.cfg.SessionTTL.Seconds()))
	h.log.Info("login succeeded", "user_id", u.ID)
	c.Redirect(http.StatusFound, mePath)
}

// me 返回已核实的当前用户，并把这次会话的 CSRF 校验值交给同源客户端。
func (h *handler) me(c *gin.Context) {
	u, _ := CurrentUser(c)
	s, _ := c.Get(sessionContextKey)
	c.Header(csrfHeader, s.(session).CSRF)
	c.JSON(http.StatusOK, u)
}

// logout 删除服务端会话后通知浏览器清除 Cookie。身份及 CSRF 检查在进入这里之前已完成。
func (h *handler) logout(c *gin.Context) {
	id, _ := c.Cookie(h.cfg.CookieName)
	if err := h.redis.Del(c.Request.Context(), sessionPrefix+id).Err(); err != nil {
		h.fail(c, http.StatusServiceUnavailable, "session_store_unavailable")
		return
	}
	h.cookie(c, h.cfg.CookieName, "", "/", -1)
	u, _ := CurrentUser(c)
	h.log.Info("logout succeeded", "user_id", u.ID)
	c.Status(http.StatusNoContent)
}

// cookie 设置浏览器保存的值。HttpOnly 限制网页脚本读取，SameSite=Lax 允许门户顶层跳回平台。
func (h *handler) cookie(c *gin.Context, name, value, path string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name: name, Value: value, Path: path, MaxAge: maxAge,
		HttpOnly: true, Secure: h.cfg.CookieSecure, SameSite: http.SameSiteLaxMode,
	})
}

// fail 返回固定错误码，日志只记录路由和状态等信息，避免把授权码等查询参数写入日志。
func (h *handler) fail(c *gin.Context, status int, code string) {
	if status >= 400 && (status != http.StatusUnauthorized || c.FullPath() == config.CallbackPath) {
		h.log.Warn("request rejected", "route", c.FullPath(), "status", status, "code", code)
	}
	c.AbortWithStatusJSON(status, gin.H{"error": code})
}

// userFailure 将账号不可用、找不到账号和数据库故障转换为不同的接口响应。
func (h *handler) userFailure(c *gin.Context, err error) {
	switch {
	case errors.Is(err, user.ErrDisabled):
		h.fail(c, http.StatusForbidden, "user_disabled")
	case errors.Is(err, user.ErrNotFound):
		h.fail(c, http.StatusUnauthorized, "authentication_required")
	default:
		h.databaseFailure(c, err)
	}
}

// databaseFailure 区分数据库连接故障和查询执行异常，让调用方知道故障类型。
func (h *handler) databaseFailure(c *gin.Context, err error) {
	var connection *net.OpError
	var serverError *pgconn.PgError
	offline := errors.As(err, &serverError) &&
		(strings.HasPrefix(serverError.Code, "08") || serverError.Code == "57P01" || serverError.Code == "57P03")
	if offline || errors.As(err, &connection) || errors.Is(err, context.DeadlineExceeded) {
		h.fail(c, http.StatusServiceUnavailable, "database_unavailable")
		return
	}
	h.fail(c, http.StatusInternalServerError, "database_error")
}

// portalFailure 把门户通信失败转换成平台约定的状态码和错误码。
func (h *handler) portalFailure(c *gin.Context, err error) {
	switch err {
	case errPortalUnavailable:
		h.fail(c, http.StatusServiceUnavailable, "portal_unavailable")
	case errPortalTimeout:
		h.fail(c, http.StatusGatewayTimeout, "portal_timeout")
	case errInvalidGrant:
		h.fail(c, http.StatusBadRequest, "invalid_authorization_code")
	case errPortalRateLimit:
		h.fail(c, http.StatusTooManyRequests, "portal_rate_limited")
	default:
		h.fail(c, http.StatusBadGateway, "portal_invalid_response")
	}
}
