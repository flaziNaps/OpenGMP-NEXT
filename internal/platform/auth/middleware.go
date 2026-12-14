package auth

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/user"
)

// 在同一次请求内保存已核实的账号和会话，后续处理函数可以直接取用。
const userContextKey = "platform.auth.user"
const sessionContextKey = "platform.auth.session"

// CurrentUser 读取这次请求已核实的用户。第二个返回值表示是否找到。
func CurrentUser(c *gin.Context) (user.User, bool) {
	value, _ := c.Get(userContextKey)
	u, ok := value.(user.User)
	return u, ok
}

// RequireRole 在确认用户身份后，检查该用户是否拥有接口要求的角色。
func RequireRole(role user.Role) gin.HandlerFunc {
	return func(c *gin.Context) {
		u, ok := CurrentUser(c)
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "authentication_required"})
			return
		}
		if u.Role != role {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "permission_denied"})
			return
		}
		c.Next()
	}
}

// authenticate 是受保护接口的统一入口。请求只有通过这里的检查，才会交给具体接口处理。
func (h *handler) authenticate(c *gin.Context) {
	// 登录、门户回调和健康检查需要在用户尚未登录时也能访问，因此显式放行。
	if c.Request.Method == http.MethodGet {
		switch c.FullPath() {
		case loginPath, config.CallbackPath, "/healthz", "/readyz":
			c.Next()
			return
		}
	}
	// 先从浏览器 Cookie 取得会话编号，再去 Redis 查它对应的登录记录。
	id, err := c.Cookie(h.cfg.CookieName)
	if err != nil || !validID(id) {
		h.fail(c, http.StatusUnauthorized, "authentication_required")
		return
	}
	ctx := c.Request.Context()
	s, err := loadSession(ctx, h.redis, id)
	if errors.Is(err, errMissing) {
		h.fail(c, http.StatusUnauthorized, "authentication_required")
		return
	}
	if err != nil {
		h.fail(c, http.StatusServiceUnavailable, "session_store_unavailable")
		return
	}
	// 每次从 PostgreSQL 读取账号状态和角色。管理员禁用账号后，已有会话也会在这里被拒绝。
	u, err := h.users.Current(ctx, s.UserID)
	if err != nil {
		h.userFailure(c, err)
		return
	}
	// 可能修改数据的请求必须带上平台的访问来源和本次会话的校验值。
	// 这能防止其他网站借浏览器自动附带的 Cookie 发起操作，也就是跨站请求伪造（CSRF）。
	switch c.Request.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	default:
		origins := c.Request.Header.Values("Origin")
		tokens := c.Request.Header.Values(csrfHeader)
		if len(origins) != 1 || origins[0] != h.cfg.Origin ||
			len(tokens) != 1 || !validID(tokens[0]) || !equalSecret(tokens[0], s.CSRF) {
			h.fail(c, http.StatusForbidden, "csrf_rejected")
			return
		}
	}
	c.Set(userContextKey, u)
	c.Set(sessionContextKey, s)
	c.Next()
}

// CurrentUserID 返回已认证的本地用户编号，缺少身份时返回空字符串。
func CurrentUserID(c *gin.Context) string {
	u, _ := CurrentUser(c)
	return u.ID
}
