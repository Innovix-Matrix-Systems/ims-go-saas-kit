package auth_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Innovix-Matrix-Systems/ims-go-saas-kit/internal/testkit"
)

const profile = "/api/v1/user/profile"

// signIn signs a browser app in and returns its cookie; the token never
// appears in the response.
func signIn(t *testing.T, app *testkit.App, client, email string, remember bool) *http.Cookie {
	t.Helper()
	var data struct {
		Status string  `json:"status"`
		Token  *string `json:"token"`
	}
	response := app.Browser(client).Post("/api/v1/login", map[string]any{
		"email": email, "password": testkit.Password, "device": "browser", "remember": remember,
	}).Status(t, http.StatusOK)
	response.Data(t, &data)
	if data.Token != nil {
		t.Fatalf("a cookie sign-in returned the token in the body")
	}
	cookie := app.SessionCookie(client, response)
	if cookie == nil {
		t.Fatalf("no %s cookie: %v", app.CookieName(client), response.Header().Values("Set-Cookie"))
	}
	return cookie
}

// tokenLifetime is how long the newest token of a user lives.
func tokenLifetime(t *testing.T, app *testkit.App, userID int64) time.Duration {
	t.Helper()
	var created, expires time.Time
	if err := app.Pool.QueryRow(context.Background(), `SELECT created_at, expires_at FROM personal_access_tokens
		WHERE tokenable_id = $1 ORDER BY id DESC LIMIT 1`, userID).Scan(&created, &expires); err != nil {
		t.Fatal(err)
	}
	return expires.Sub(created).Round(time.Hour)
}

func TestCookieSignIn(t *testing.T) {
	app := testkit.New(t)
	user := app.User(t)

	cookie := signIn(t, app, "app", user.Email, false)
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" {
		t.Fatalf("cookie = %+v, want HttpOnly, SameSite=Strict, Path=/", cookie)
	}
	if cookie.MaxAge != 0 {
		t.Fatalf("MaxAge = %d, want a browser-session cookie without \"keep me signed in\"", cookie.MaxAge)
	}
	if got := tokenLifetime(t, app, user.ID); got != 24*time.Hour {
		t.Fatalf("token lifetime = %s, want 24h", got)
	}
	app.Browser("app", cookie).Get(profile).Status(t, http.StatusOK)

	// The header says which cookie to read: without it the cookie is ignored.
	app.Guest().Header("Cookie", cookie.Name+"="+cookie.Value).Get(profile).Status(t, http.StatusUnauthorized)

	// Without the header a sign-in answers as it always did.
	response := app.Guest().Post("/api/v1/login", map[string]any{
		"email": user.Email, "password": testkit.Password, "device": "cli", "remember": true,
	}).Status(t, http.StatusOK)
	var data struct {
		Token *string `json:"token"`
	}
	response.Data(t, &data)
	if data.Token == nil || len(response.Result().Cookies()) != 0 {
		t.Fatalf("bearer sign-in: token = %v, cookies = %v", data.Token, response.Result().Cookies())
	}
	if got := tokenLifetime(t, app, user.ID); got != 24*time.Hour {
		t.Fatalf("a bearer sign-in got a %s token by asking to be remembered", got)
	}
}

func TestCookieRememberMe(t *testing.T) {
	app := testkit.New(t)
	user := app.User(t)

	cookie := signIn(t, app, "app", user.Email, true)
	thirtyDays := 30 * 24 * time.Hour
	if age := time.Duration(cookie.MaxAge) * time.Second; age < thirtyDays-time.Hour || age > thirtyDays {
		t.Fatalf("MaxAge = %s, want 30 days", age)
	}
	if got := tokenLifetime(t, app, user.ID); got != thirtyDays {
		t.Fatalf("token lifetime = %s, want 30 days", got)
	}

	// The dashboard has no "keep me signed in": its cookie lasts as long as
	// the token, even when it asks.
	cookie = signIn(t, app, "dashboard", user.Email, true)
	if age := time.Duration(cookie.MaxAge) * time.Second; age < 23*time.Hour || age > 24*time.Hour {
		t.Fatalf("dashboard MaxAge = %s, want 24h", age)
	}
}

func TestCookieRequestsMustBeSameOrigin(t *testing.T) {
	app := testkit.New(t)
	user := app.User(t)
	cookie := signIn(t, app, "app", user.Email, false)
	request := func(headers ...string) *testkit.Client {
		client := app.Browser("app", cookie)
		for i := 0; i+1 < len(headers); i += 2 {
			client.Header(headers[i], headers[i+1])
		}
		return client
	}

	request("Sec-Fetch-Site", "same-origin").Get(profile).Status(t, http.StatusOK)
	request("Origin", "http://example.com").Get(profile).Status(t, http.StatusOK) // httptest's request host
	for _, refused := range [][]string{
		{"Sec-Fetch-Site", "cross-site"},
		{"Sec-Fetch-Site", "same-site"}, // a sibling subdomain
		{"Origin", "https://evil.example"},
		{"Origin", "null"},
	} {
		request(refused...).Get(profile).Status(t, http.StatusForbidden)
		request(refused...).Post("/api/v1/logout", nil).Status(t, http.StatusForbidden)
	}
	request().Get(profile).Status(t, http.StatusOK) // the refusals changed nothing

	// Another site cannot sign a browser in either (login CSRF).
	response := app.Browser("app").Header("Sec-Fetch-Site", "cross-site").Post("/api/v1/login", map[string]any{
		"email": user.Email, "password": testkit.Password, "device": "browser",
	}).Status(t, http.StatusForbidden)
	if len(response.Result().Cookies()) != 0 {
		t.Fatalf("a refused sign-in set a cookie")
	}

	// A bearer header wins over a cookie; another scheme does not hide it.
	request("Authorization", "Bearer 999999|nonsense").Get(profile).Status(t, http.StatusUnauthorized)
	request("Authorization", "Basic c3RhZ2luZzpwYXNz").Get(profile).Status(t, http.StatusOK)
}

func TestCookieLogoutAndRevocation(t *testing.T) {
	app := testkit.New(t)
	user := app.User(t)
	appSession := signIn(t, app, "app", user.Email, false)
	dashboard := signIn(t, app, "dashboard", user.Email, false)

	// The two cookies are separate: the dashboard header does not read the
	// app's, and signing one out leaves the other.
	app.Browser("dashboard", appSession).Get(profile).Status(t, http.StatusUnauthorized)
	response := app.Browser("app", appSession).Post("/api/v1/logout", nil).Status(t, http.StatusNoContent)
	if cleared := app.SessionCookie("app", response); cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("logout did not clear the cookie: %v", response.Header().Values("Set-Cookie"))
	}
	app.Browser("dashboard", dashboard).Get(profile).Status(t, http.StatusOK)

	// A cookie whose token is gone is cleared on the 401.
	response = app.Browser("app", appSession).Get(profile).Status(t, http.StatusUnauthorized)
	if cleared := app.SessionCookie("app", response); cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("a dead cookie was not cleared: %v", response.Header().Values("Set-Cookie"))
	}
}

func TestCookieSessionsTurnedOff(t *testing.T) {
	t.Setenv("AUTH_COOKIE_SESSIONS", "false")
	app := testkit.New(t)
	user := app.User(t)

	response := app.Browser("app").Post("/api/v1/login", map[string]any{
		"email": user.Email, "password": testkit.Password, "device": "browser", "remember": true,
	}).Status(t, http.StatusOK)
	var data struct {
		Token *string `json:"token"`
	}
	response.Data(t, &data)
	if data.Token == nil || len(response.Result().Cookies()) != 0 {
		t.Fatalf("with cookie sessions off: token = %v, cookies = %v", data.Token, response.Result().Cookies())
	}
	app.Browser("app", &http.Cookie{Name: app.CookieName("app"), Value: strings.ReplaceAll(*data.Token, "|", "%7C")}).
		Get(profile).Status(t, http.StatusUnauthorized)
}
