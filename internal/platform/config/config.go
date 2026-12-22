// Package config 在服务启动时读取配置，并检查登录与 Cookie 设置是否符合运行环境。
package config

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// PortalIssuer 是用于确认身份提供方来源的地址。平台信任已登记的 OpenGMS 地址。
const PortalIssuer = "https://geomodeling.njnu.edu.cn/ogms-api/oidc"

// CallbackPath 是门户授权回调的路由路径，配置的回调 URL 必须使用该路径。
const CallbackPath = "/api/v1/auth/callback"

// Config 汇总服务监听地址、外部连接、门户登录和会话设置。
type Config struct {
	TicketMaxBytes                              int64
	Data                                        Data
	Model                                       Model
	Env, HTTPAddr                               string
	DatabaseURL, RedisAddr, RedisPassword       string
	Issuer, ClientID, ClientSecret, RedirectURL string
	Origin, CookieName                          string
	CookieSecure, PKCE, UserInfo                bool
	StateTTL, SessionTTL                        time.Duration
	LoginLimit                                  int64
}

// LoadTicketMaxBytes 读取单票逻辑副本总字节上限，仅在未设置时使用默认值。
func LoadTicketMaxBytes() (int64, error) {
	return positive("ACCESS_TICKET_MAX_BYTES", "5000000000")
}

// Load 从环境变量读取设置，未提供的项目使用默认值。无法识别的设置会阻止启动。
func Load() (Config, error) {
	c := Config{
		Env:           env("APP_ENV", "production"),
		HTTPAddr:      env("HTTP_ADDR", "127.0.0.1:8080"),
		DatabaseURL:   os.Getenv("DATABASE_URL"),
		RedisAddr:     env("REDIS_ADDR", "127.0.0.1:6379"),
		RedisPassword: os.Getenv("REDIS_PASSWORD"),
		Issuer:        os.Getenv("OIDC_ISSUER"),
		ClientID:      os.Getenv("OIDC_CLIENT_ID"),
		ClientSecret:  os.Getenv("OIDC_CLIENT_SECRET"),
		RedirectURL:   os.Getenv("OIDC_REDIRECT_URL"),
		CookieName:    env("AUTH_COOKIE_NAME", "ogmp_session"),
	}
	// 开关设置必须能解析成真或假。
	for _, setting := range []struct {
		key, fallback string
		dest          *bool
	}{
		{"AUTH_COOKIE_SECURE", "true", &c.CookieSecure},
		{"AUTH_PKCE_ENABLED", "true", &c.PKCE},
		{"OIDC_USERINFO_ENABLED", "false", &c.UserInfo},
	} {
		value, err := strconv.ParseBool(env(setting.key, setting.fallback))
		if err != nil {
			return c, fmt.Errorf("%s must be a boolean", setting.key)
		}
		*setting.dest = value
	}
	// 会话和临时登录记录都要有明确的时限，且以整秒设置。
	for _, setting := range []struct {
		key, fallback string
		dest          *time.Duration
	}{
		{"AUTH_STATE_TTL", "5m", &c.StateTTL},
		{"AUTH_SESSION_TTL", "1h", &c.SessionTTL},
	} {
		value, err := time.ParseDuration(env(setting.key, setting.fallback))
		if err != nil || value < time.Second || value%time.Second != 0 {
			return c, fmt.Errorf("%s must be a positive duration in whole seconds", setting.key)
		}
		*setting.dest = value
	}
	var err error
	c.TicketMaxBytes, err = LoadTicketMaxBytes()
	if err != nil {
		return c, err
	}
	c.Model, err = LoadModel()
	if err != nil {
		return c, err
	}
	c.Data, err = LoadData()
	if err != nil {
		return c, err
	}
	c.LoginLimit, err = strconv.ParseInt(env("AUTH_LOGIN_LIMIT_PER_MINUTE", "60"), 10, 64)
	if err != nil || c.LoginLimit < 1 {
		return c, errors.New("AUTH_LOGIN_LIMIT_PER_MINUTE must be a positive integer")
	}
	for _, listener := range []struct{ key, addr string }{
		{"HTTP_ADDR", c.HTTPAddr}, {"REDIS_ADDR", c.RedisAddr},
	} {
		host, port, err := net.SplitHostPort(listener.addr)
		number, portErr := strconv.ParseUint(port, 10, 16)
		if err != nil || portErr != nil || number == 0 || (listener.key == "REDIS_ADDR" && host == "") {
			return c, fmt.Errorf("%s must be a TCP host:port address", listener.key)
		}
	}
	if err := c.Validate(); err != nil {
		return c, err
	}
	// Origin 只包含协议、主机和端口，用于核对有副作用的请求来自平台页面。
	redirect, _ := url.Parse(c.RedirectURL)
	host := strings.ToLower(redirect.Host)
	if port := redirect.Port(); (redirect.Scheme == "https" && port == "443") || (redirect.Scheme == "http" && port == "80") {
		// 浏览器通常省略默认端口，这里也省略，保留 IPv6 地址原有的方括号。
		host = strings.TrimSuffix(strings.ToLower(redirect.Host), ":"+port)
	}
	c.Origin = redirect.Scheme + "://" + host
	return c, nil
}

// Validate 检查门户地址、回调地址和 Cookie 设置。正式环境要求 HTTPS 和 Secure Cookie。
func (c Config) Validate() error {
	local := c.Env == "development" || c.Env == "test"
	if !local && c.Env != "production" {
		return errors.New("APP_ENV must be production, development, or test")
	}
	if strings.TrimSpace(c.ClientID) == "" || strings.TrimSpace(c.ClientSecret) == "" {
		return errors.New("OIDC_CLIENT_ID and OIDC_CLIENT_SECRET are required")
	}
	if c.Issuer != PortalIssuer {
		return errors.New("OIDC_ISSUER must match the trusted OpenGMS issuer")
	}
	redirect, err := endpoint(c.RedirectURL)
	if err != nil || redirect.EscapedPath() != CallbackPath {
		return errors.New("OIDC_REDIRECT_URL must be an absolute URL ending in " + CallbackPath)
	}
	if redirect.Scheme != "https" && (!local || !isLoopback(redirect) || c.CookieSecure) {
		return errors.New("HTTP callbacks require an insecure cookie and a loopback development or test URL")
	}
	if !c.CookieSecure && (!local || !isLoopback(redirect)) {
		return errors.New("AUTH_COOKIE_SECURE must be true outside loopback development or test")
	}
	cookie := http.Cookie{Name: c.CookieName}
	if err := cookie.Valid(); err != nil ||
		(!c.CookieSecure && (strings.HasPrefix(c.CookieName, "__Host-") || strings.HasPrefix(c.CookieName, "__Secure-"))) {
		return errors.New("AUTH_COOKIE_NAME is invalid for the configured cookie policy")
	}
	return nil
}

// endpoint 要求完整的网页地址，禁止在地址里嵌入账号、查询参数或片段。
func endpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" ||
		u.ForceQuery || strings.Contains(raw, "#") || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("invalid URL")
	}
	return u, nil
}

// isLoopback 判断地址是否指向当前机器。本地开发时可用这些地址测试 HTTP 回调。
func isLoopback(u *url.URL) bool {
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return false
	}
}

func env(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}
