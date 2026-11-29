package authn

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Innovix-Matrix-Systems/ims-go-saas-kit/internal/apperr"
	"github.com/Innovix-Matrix-Systems/ims-go-saas-kit/internal/config"
	"github.com/Innovix-Matrix-Systems/ims-go-saas-kit/internal/platform/httpx"
)

// Cookie sessions keep the browser apps' access token in an HttpOnly cookie,
// out of reach of page scripts. It is the same token as a bearer one: same
// table, expiry and revocation. Every other client keeps using
// "Authorization: Bearer".
//
// A browser app names itself in SessionClientHeader on every request. That
// header asks a sign-in to answer with a cookie instead of the token, and
// says which cookie authenticates a later request. Another origin cannot send
// it without a CORS preflight, and a cookie request must also be same-origin
// (Check), so a cross-site page cannot act with the caller's cookie.

// SessionClientHeader names the browser app making the request.
const SessionClientHeader = "X-Session-Client"

// The browser apps that sign in with cookies. Each has its own cookie, so
// signing in to the developer dashboard does not replace the app's session.
const (
	SessionClientApp       = "app"
	SessionClientDashboard = "dashboard"
)

// CookieSessions reads and writes the session cookies. A nil value, or
// AUTH_COOKIE_SESSIONS=false, leaves every request bearer-only.
type CookieSessions struct {
	enabled bool
	prefix  string
	secure  bool   // Secure even when a request looks like plain HTTP
	appHost string // APP_URL's host, accepted as the request's own origin
	// defaultLifetime is a token's normal lifetime (0 = never expires).
	defaultLifetime time.Duration
	rememberFor     time.Duration
}

// NewCookieSessions builds the cookie settings from the configuration.
func NewCookieSessions(cfg *config.Config) *CookieSessions {
	sessions := &CookieSessions{
		enabled:         cfg.Auth.CookieSessions,
		prefix:          cookiePrefix(cfg.App.Name),
		secure:          cfg.IsProduction(),
		defaultLifetime: cfg.Auth.TokenExpiration,
		rememberFor:     cfg.Auth.RememberFor,
	}
	if parsed, err := url.Parse(cfg.App.URL); err == nil {
		sessions.appHost = parsed.Host
		sessions.secure = sessions.secure || parsed.Scheme == "https"
	}
	return sessions
}

// cookiePrefix makes the application name safe in a cookie name. Cookies are
// shared by every port of a host, so two projects on localhost need their own.
func cookiePrefix(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ' || r == '.':
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "app"
	}
	return b.String()
}

// Client is the browser app the request names, or "" when it asks for no
// cookie session (or cookie sessions are off).
func (c *CookieSessions) Client(r *http.Request) string {
	if c == nil || !c.enabled {
		return ""
	}
	switch client := r.Header.Get(SessionClientHeader); client {
	case SessionClientApp, SessionClientDashboard:
		return client
	default:
		return ""
	}
}

// Name is the cookie that holds a client's session.
func (c *CookieSessions) Name(client string) string {
	if client == SessionClientDashboard {
		return c.prefix + "_dev_session"
	}
	return c.prefix + "_session"
}

// Check refuses a cookie request that another site made: the browser's
// Sec-Fetch-Site must say same-origin, or, without that header, an Origin (if
// any) must be the request's own host or APP_URL's.
func (c *CookieSessions) Check(r *http.Request) error {
	refused := apperr.New(apperr.Forbidden, "A cookie session cannot be used from another site.")
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		if site == "same-origin" {
			return nil
		}
		return refused
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return nil
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		return refused
	}
	if strings.EqualFold(parsed.Host, r.Host) || strings.EqualFold(parsed.Host, c.appHost) {
		return nil
	}
	return refused
}

// Token is the access token in the request's cookie, with the client it
// belongs to; both are "" when the request carries no cookie session.
func (c *CookieSessions) Token(r *http.Request) (client, token string) {
	client = c.Client(r)
	if client == "" {
		return "", ""
	}
	cookie, err := r.Cookie(c.Name(client))
	if err != nil || cookie.Value == "" {
		return "", ""
	}
	raw, err := url.QueryUnescape(cookie.Value)
	if err != nil {
		return "", ""
	}
	return client, raw
}

// RequestContext prepares a sign-in that will answer with a cookie: it
// refuses another site's request and, for the app's "keep me signed in",
// gives the token the longer lifetime. Bearer sign-ins pass through as they
// are, so they cannot ask for a longer token.
func (c *CookieSessions) RequestContext(r *http.Request, remember bool) (context.Context, error) {
	client := c.Client(r)
	if client == "" {
		return r.Context(), nil
	}
	if err := c.Check(r); err != nil {
		return nil, err
	}
	if remember && client == SessionClientApp && c.rememberFor > 0 {
		return withTokenLifetime(r.Context(), c.rememberFor), nil
	}
	return r.Context(), nil
}

// Set stores the token in the client's cookie. The dashboard keeps it until
// the token expires; the app does so only for a remembered sign-in (a token
// that outlives the default), and otherwise until the browser closes.
func (c *CookieSessions) Set(w http.ResponseWriter, r *http.Request, client string, token Token) {
	cookie := c.cookie(r, client)
	cookie.Value = url.QueryEscape(token.PlainText)
	if token.ExpiresAt != nil {
		left := time.Until(*token.ExpiresAt)
		if client == SessionClientDashboard || left > c.defaultLifetime+time.Minute {
			cookie.MaxAge = int(left.Seconds())
		}
	}
	http.SetCookie(w, cookie)
}

// Clear removes the client's cookie.
func (c *CookieSessions) Clear(w http.ResponseWriter, r *http.Request, client string) {
	cookie := c.cookie(r, client)
	cookie.MaxAge = -1
	http.SetCookie(w, cookie)
}

func (c *CookieSessions) cookie(r *http.Request, client string) *http.Cookie {
	return &http.Cookie{
		Name:     c.Name(client),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   c.secure || httpx.IsHTTPS(r),
	}
}

type tokenLifetimeKey struct{}

// withTokenLifetime makes the tokens issued under ctx live this long instead
// of AUTH_TOKEN_EXPIRATION.
func withTokenLifetime(ctx context.Context, lifetime time.Duration) context.Context {
	return context.WithValue(ctx, tokenLifetimeKey{}, lifetime)
}

func tokenLifetime(ctx context.Context, fallback time.Duration) time.Duration {
	if lifetime, ok := ctx.Value(tokenLifetimeKey{}).(time.Duration); ok {
		return lifetime
	}
	return fallback
}
