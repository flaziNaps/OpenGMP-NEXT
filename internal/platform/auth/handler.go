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
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/oauth2"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/httpapi"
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
	httpapi.Errors
	redis     *redis.Client
	discovery sync.RWMutex
	retry     time.Time
	failure   error
}

// Register 启用默认身份保护并注册登录、回调、会话和用户接口。
func Register(router *gin.Engine, cfg config.Config, client *Client, pool *pgxpool.Pool, rdb *redis.Client, logger *slog.Logger) {
	h := &handler{cfg: cfg, oidc: client, users: user.NewService(user.NewRepository(pool)), redis: rdb, Errors: httpapi.Errors{Log: logger}}
	router.Use(h.authenticate)
	router.GET(loginPath, h.login)
	router.GET(config.CallbackPath, h.callback)
	router.GET(mePath, h.me)
	router.POST("/api/v1/auth/logout", h.logout)
}

// 只有登录和回调触发重试。首个请求发起发现，其他请求快速失败，不启动后台任务。
func (h *handler) portal(ctx context.Context) (*Client, error) {
	if h.discovery.TryRLock() {
		client := h.oidc
		h.discovery.RUnlock()
		if client != nil {
			return client, nil
		}
	}
	if !h.discovery.TryLock() {
		return nil, errPortalUnavailable
	}
	defer h.discovery.Unlock()
	if h.oidc != nil {
		return h.oidc, nil
	}
	if time.Now().Before(h.retry) {
		return nil, h.failure
	}
	h.oidc, h.failure = Discover(ctx, h.cfg)
	h.retry = time.Now().Add(time.Second)
	return h.oidc, h.failure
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
		h.Fail(c, http.StatusServiceUnavailable, "session_store_unavailable")
		return
	}
	if count > h.cfg.LoginLimit {
		c.Header("Retry-After", "60")
		h.Fail(c, http.StatusTooManyRequests, "login_rate_limited")
		return
	}
	client, err := h.portal(ctx)
	if err != nil {
		h.portalFailure(c, err)
		return
	}
	// 创建三个独立的随机值。state 用来找回这次登录，Browser 绑定发起登录的浏览器，
	// Nonce 会在门户签发的身份令牌中返回，用来确认令牌属于这次登录。
	var state string
	var tx loginTransaction
	for _, dest := range []*string{&state, &tx.Browser, &tx.Nonce} {
		*dest, err = randomID()
		if err != nil {
			h.Fail(c, http.StatusInternalServerError, "internal_error")
			return
		}
	}
	// 启用 PKCE 时，向门户发送由校验值计算出的摘要，原始校验值留到换码时提交。
	if client.pkce {
		tx.Verifier = oauth2.GenerateVerifier()
	}
	if err := saveJSON(ctx, h.redis, statePrefix+state, tx, h.cfg.StateTTL); err != nil {
		h.Fail(c, http.StatusServiceUnavailable, "session_store_unavailable")
		return
	}
	// 临时 Cookie 只会发往回调路径，用来证明回来的浏览器就是发起登录的浏览器。
	h.cookie(c, callbackCookiePrefix+state, tx.Browser, config.CallbackPath, int(h.cfg.StateTTL.Seconds()))
	c.Redirect(http.StatusFound, client.authorizationURL(state, tx))
}

// callback 是门户完成授权后让浏览器访问的地址。校验通过后才会建立本地会话。
func (h *handler) callback(c *gin.Context) {
	query := c.Request.URL.Query()
	state, code, denied := query.Get("state"), query.Get("code"), query.Get("error")
	// 正常回调包含一个 state，另带一个授权码，或带一个授权错误。
	if !validID(state) || len(query["state"]) != 1 ||
		(denied == "" && (code == "" || len(query["code"]) != 1)) ||
		(denied != "" && (query.Has("code") || len(query["error"]) != 1)) {
		h.Fail(c, http.StatusBadRequest, "invalid_callback")
		return
	}
	cookieName := callbackCookiePrefix + state
	browser, err := c.Cookie(cookieName)
	if err != nil || !validID(browser) {
		h.Fail(c, http.StatusBadRequest, "invalid_login_transaction")
		return
	}
	ctx := c.Request.Context()
	// Redis 在一次操作中核对浏览器标识并删除记录，防止同一登录请求被重复使用。
	data, err := consumeTransaction.Run(ctx, h.redis, []string{statePrefix + state}, browser).Text()
	if errors.Is(err, redis.Nil) {
		h.Fail(c, http.StatusBadRequest, "invalid_login_transaction")
		return
	}
	if err != nil {
		h.Fail(c, http.StatusServiceUnavailable, "session_store_unavailable")
		return
	}
	h.cookie(c, cookieName, "", config.CallbackPath, -1)
	if denied != "" {
		switch denied {
		case "access_denied":
			h.Fail(c, http.StatusBadRequest, "authorization_denied")
		case "temporarily_unavailable":
			h.Fail(c, http.StatusServiceUnavailable, "portal_unavailable")
		default:
			h.Fail(c, http.StatusBadGateway, "portal_authorization_failed")
		}
		return
	}
	var tx loginTransaction
	if err := json.Unmarshal([]byte(data), &tx); err != nil {
		h.Fail(c, http.StatusInternalServerError, "internal_error")
		return
	}
	// 平台后端用授权码向门户换取并验证身份，再找到或创建对应的本地账号。
	client, err := h.portal(ctx)
	if err != nil {
		h.portalFailure(c, err)
		return
	}
	identity, err := client.exchange(ctx, code, tx)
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
		h.Fail(c, http.StatusInternalServerError, "internal_error")
		return
	}
	csrf, err := randomID()
	if err != nil {
		h.Fail(c, http.StatusInternalServerError, "internal_error")
		return
	}
	now := time.Now()
	record := session{UserID: u.ID, AuthenticatedAt: now.Unix(), ExpiresAt: now.Add(h.cfg.SessionTTL).Unix(), CSRF: csrf}
	if err := saveJSON(ctx, h.redis, sessionPrefix+id, record, h.cfg.SessionTTL); err != nil {
		h.Fail(c, http.StatusServiceUnavailable, "session_store_unavailable")
		return
	}
	// 只有后续检查全部成功才下发 Cookie。中途失败时尝试清理这条尚未交给浏览器的记录。
	published := false
	defer func() {
		if !published {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if h.redis.Del(cleanup, sessionPrefix+id).Err() != nil {
				h.Log.Warn("unpublished session cleanup failed")
			}
		}
	}()
	// 同一浏览器重新登录时，删除它携带的旧会话，让旧编号失效。
	if previous, err := c.Cookie(h.cfg.CookieName); err == nil && validID(previous) {
		if h.redis.Del(ctx, sessionPrefix+previous).Err() != nil {
			h.Fail(c, http.StatusServiceUnavailable, "session_store_unavailable")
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
	h.Log.Info("login succeeded", "user_id", u.ID)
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
		h.Fail(c, http.StatusServiceUnavailable, "session_store_unavailable")
		return
	}
	h.cookie(c, h.cfg.CookieName, "", "/", -1)
	u, _ := CurrentUser(c)
	h.Log.Info("logout succeeded", "user_id", u.ID)
	c.Status(http.StatusNoContent)
}

// cookie 设置浏览器保存的值。HttpOnly 限制网页脚本读取，SameSite=Lax 允许门户顶层跳回平台。
func (h *handler) cookie(c *gin.Context, name, value, path string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name: name, Value: value, Path: path, MaxAge: maxAge,
		HttpOnly: true, Secure: h.cfg.CookieSecure, SameSite: http.SameSiteLaxMode,
	})
}

// userFailure 将账号不可用、找不到账号和数据库故障转换为不同的接口响应。
func (h *handler) userFailure(c *gin.Context, err error) {
	switch {
	case errors.Is(err, user.ErrDisabled):
		h.Fail(c, http.StatusForbidden, "user_disabled")
	case errors.Is(err, user.ErrNotFound):
		h.Fail(c, http.StatusUnauthorized, "authentication_required")
	default:
		h.DatabaseFailure(c, err)
	}
}

// portalFailure 把门户通信失败转换成平台约定的状态码和错误码。
func (h *handler) portalFailure(c *gin.Context, err error) {
	switch err {
	case errPortalUnavailable:
		h.Fail(c, http.StatusServiceUnavailable, "portal_unavailable")
	case errPortalTimeout:
		h.Fail(c, http.StatusGatewayTimeout, "portal_timeout")
	case errInvalidGrant:
		h.Fail(c, http.StatusBadRequest, "invalid_authorization_code")
	case errPortalRateLimit:
		h.Fail(c, http.StatusTooManyRequests, "portal_rate_limited")
	default:
		h.Fail(c, http.StatusBadGateway, "portal_invalid_response")
	}
}
