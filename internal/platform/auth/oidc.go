package auth

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/user"
)

// OIDC 是平台把身份核实交给 OpenGMS 的协议。平台用门户提供的信息建立自己的会话。
const portalTimeout = 5 * time.Second

var (
	errPortalResponse    = errors.New("invalid response from identity provider")
	errPortalUnavailable = errors.New("identity provider unavailable")
	errPortalTimeout     = errors.New("identity provider timed out")
	errInvalidGrant      = errors.New("authorization code invalid or expired")
	errPortalRateLimit   = errors.New("identity provider rate limit exceeded")
)

// Client 保存访问门户时需要的配置、验证工具和网络超时设置。
type Client struct {
	oauth          oauth2.Config
	issuer         string
	keys           *oidc.RemoteKeySet
	provider       *oidc.Provider
	http           *http.Client
	pkce, userInfo bool
	timeout        time.Duration
}

// Discover 从门户的公开配置中读取授权、换码和签名公钥地址。
func Discover(ctx context.Context, cfg config.Config) (*Client, error) {
	client := &http.Client{
		Timeout:       portalTimeout,
		Transport:     portalTransport{},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	ctx, cancel := context.WithTimeout(ctx, portalTimeout)
	defer cancel()
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, client), cfg.Issuer)
	if err != nil {
		return nil, portalError(ctx, err)
	}

	endpoint := provider.Endpoint()
	// 换码请求通过 HTTP Basic 在请求头里向门户证明平台的客户端身份。
	endpoint.AuthStyle = oauth2.AuthStyleInHeader
	var metadata struct {
		JWKS string `json:"jwks_uri"`
	}
	if err := provider.Claims(&metadata); err != nil {
		return nil, errPortalResponse
	}
	issuer, err := url.Parse(cfg.Issuer)
	if err != nil {
		return nil, errPortalResponse
	}
	endpoints := []string{endpoint.AuthURL, endpoint.TokenURL, metadata.JWKS}
	if cfg.UserInfo {
		endpoints = append(endpoints, provider.UserInfoEndpoint())
	}
	// 只接受与已信任门户同源的地址，避免把授权请求或客户端凭证交给其他站点。
	for _, raw := range endpoints {
		target, err := url.Parse(raw)
		if err != nil || target.Scheme != issuer.Scheme || target.Host != issuer.Host ||
			target.Host == "" || target.User != nil || target.Fragment != "" {
			return nil, errPortalResponse
		}
	}
	return &Client{
		oauth: oauth2.Config{
			ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, RedirectURL: cfg.RedirectURL,
			Endpoint: endpoint, Scopes: []string{oidc.ScopeOpenID, "profile", "email"},
		},
		issuer: cfg.Issuer, keys: oidc.NewRemoteKeySet(oidc.ClientContext(ctx, client), metadata.JWKS),
		provider: provider, http: client, pkce: cfg.PKCE, userInfo: cfg.UserInfo, timeout: portalTimeout,
	}, nil
}

// StartupClient 仅在门户暂时不可达时允许缺省客户端，后续由登录请求重试发现。
func StartupClient(ctx context.Context, cfg config.Config) (*Client, error) {
	client, err := Discover(ctx, cfg)
	if ctx.Err() == nil && (err == errPortalUnavailable || err == errPortalTimeout || err == errPortalRateLimit) {
		return nil, nil
	}
	return client, err
}

// authorizationURL 生成浏览器应跳转到的地址，附上登录编号、资料申请范围和身份校验参数。
func (p *Client) authorizationURL(state string, tx loginTransaction) string {
	options := []oauth2.AuthCodeOption{oidc.Nonce(tx.Nonce)}
	if p.pkce {
		options = append(options, oauth2.S256ChallengeOption(tx.Verifier))
	}
	return p.oauth.AuthCodeURL(state, options...)
}

// profileClaims 对应门户资料中的可选字段。门户未返回的字段可以为空。
type profileClaims struct {
	Username      *string `json:"preferred_username"`
	DisplayName   *string `json:"name"`
	LegacyUserID  *string `json:"legacy_user_id"`
	Email         *string `json:"email"`
	EmailVerified *bool   `json:"email_verified"`
}

// exchange 由后端用一次性授权码换取令牌，通过验证后只返回本地账号需要的身份资料。
func (p *Client) exchange(ctx context.Context, code string, tx loginTransaction) (user.Identity, error) {
	ctx, cancel := context.WithTimeout(oidc.ClientContext(ctx, p.http), p.timeout)
	defer cancel()
	var options []oauth2.AuthCodeOption
	if p.pkce {
		options = append(options, oauth2.VerifierOption(tx.Verifier))
	}
	token, err := p.oauth.Exchange(ctx, code, options...)
	if err != nil {
		return user.Identity{}, portalError(ctx, err)
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok || raw == "" {
		return user.Identity{}, errPortalResponse
	}
	// 用门户公钥验证签名，确认令牌是门户签给本平台的，并且仍在有效期内。
	keyCheck := &keyVerification{keys: p.keys}
	verifier := oidc.NewVerifier(p.issuer, keyCheck,
		&oidc.Config{ClientID: p.oauth.ClientID, SupportedSigningAlgs: []string{oidc.RS256}})
	idToken, err := verifier.Verify(ctx, raw)
	if err != nil {
		if keyCheck.err != nil {
			err = keyCheck.err
		}
		return user.Identity{}, portalError(ctx, err)
	}
	// 再确认令牌属于这次登录，含有用户编号，且签发时间合理。
	now := time.Now()
	if idToken.Subject == "" || tx.Nonce == "" || !equalSecret(idToken.Nonce, tx.Nonce) ||
		idToken.IssuedAt.IsZero() || idToken.IssuedAt.Unix() <= 0 ||
		idToken.IssuedAt.After(now.Add(time.Minute)) || !idToken.Expiry.After(idToken.IssuedAt) {
		return user.Identity{}, errPortalResponse
	}
	// 令牌包含访问令牌摘要时，也检查两份令牌是否来自同一次换码。
	if idToken.AccessTokenHash != "" && idToken.VerifyAccessToken(token.AccessToken) != nil {
		return user.Identity{}, errPortalResponse
	}
	var claims struct {
		profileClaims
		AuthorizedParty string `json:"azp"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return user.Identity{}, errPortalResponse
	}
	// 这里仅信任已登记的平台客户端作为令牌的接收方。
	if len(idToken.Audience) != 1 || (claims.AuthorizedParty != "" && claims.AuthorizedParty != p.oauth.ClientID) {
		return user.Identity{}, errPortalResponse
	}
	profile := claims.profileClaims
	// 配置开启时向门户补取资料。只有两份资料的用户编号一致才可合并。
	if p.userInfo {
		info, err := p.provider.UserInfo(ctx, oauth2.StaticTokenSource(token))
		if err != nil {
			return user.Identity{}, portalError(ctx, err)
		}
		if info.Subject != idToken.Subject {
			return user.Identity{}, errPortalResponse
		}
		// 在现有资料上补充，保留用户资料接口没有返回的字段。
		if err := info.Claims(&profile); err != nil {
			return user.Identity{}, errPortalResponse
		}
	}
	return user.Identity{
		Issuer: idToken.Issuer, Subject: idToken.Subject, LegacyUserID: profile.LegacyUserID,
		Profile: user.Profile{
			Username: profile.Username, DisplayName: profile.DisplayName,
			Email: profile.Email, EmailVerified: profile.EmailVerified,
		},
	}, nil
}

// keyVerification 让 go-oidc 管理和更新公钥。本层保留原始错误，便于区分门户不可用和令牌验证失败。
type keyVerification struct {
	keys *oidc.RemoteKeySet
	err  error
}

// VerifySignature 保留公钥校验的原始错误，供换码流程识别门户故障。
func (v *keyVerification) VerifySignature(ctx context.Context, raw string) ([]byte, error) {
	payload, err := v.keys.VerifySignature(ctx, raw)
	v.err = err
	return payload, err
}

// portalTransport 控制与门户通信时允许读取的响应大小，并识别限流、超时和不可用。
type portalTransport struct{}

// RoundTrip 在交付门户响应前限制响应体大小，并归类可识别的门户故障。
func (portalTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	var failure error
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		failure = errPortalRateLimit
	case http.StatusServiceUnavailable:
		failure = errPortalUnavailable
	case http.StatusGatewayTimeout:
		failure = errPortalTimeout
	}
	if failure != nil {
		_ = resp.Body.Close()
		return nil, failure
	}
	resp.Body = http.MaxBytesReader(nil, resp.Body, 1<<20)
	return resp, nil
}

// portalError 将门户和网络错误归入平台定义的类别，避免把门户原始响应暴露给客户端。
func portalError(ctx context.Context, err error) error {
	for _, failure := range []error{errPortalUnavailable, errPortalRateLimit, errPortalTimeout} {
		if errors.Is(err, failure) {
			return failure
		}
	}
	var cert *tls.CertificateVerificationError
	if errors.As(err, &cert) {
		return errPortalResponse
	}
	var network net.Error
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &network) && network.Timeout()) {
		return errPortalTimeout
	}
	var response *oauth2.RetrieveError
	if errors.As(err, &response) && response.Response.StatusCode == http.StatusBadRequest && response.ErrorCode == "invalid_grant" {
		return errInvalidGrant
	}
	var connection *net.OpError
	var dns *net.DNSError
	if errors.As(err, &connection) || errors.As(err, &dns) {
		return errPortalUnavailable
	}
	return errPortalResponse
}

// equalSecret 使用固定时间比较同长度的值，减少通过比较耗时推测内容的机会。
func equalSecret(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
