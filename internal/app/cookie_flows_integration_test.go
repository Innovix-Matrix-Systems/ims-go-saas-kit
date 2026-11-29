package app_test

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/Innovix-Matrix-Systems/ims-go-saas-kit/internal/authn"
	"github.com/Innovix-Matrix-Systems/ims-go-saas-kit/internal/testkit"
)

// Every way of signing in and every way a session ends, driven as a browser
// app: the token only ever travels in the cookie
// (docs/guides/authentication.md#cookie-sessions).

const newPassword = "a-new-passphrase"

// cookieClient is the browser after a response set its session cookie.
func cookieClient(t *testing.T, app *testkit.App, client string, response *testkit.Response) *testkit.Client {
	t.Helper()
	cookie := app.SessionCookie(client, response)
	if cookie == nil || cookie.MaxAge < 0 {
		t.Fatalf("no session cookie (%d): %s", response.Code, response.Body.String())
	}
	var data loginAnswer
	response.Data(t, &data)
	if data.Token != nil {
		t.Fatal("the token was returned in the body of a cookie session")
	}
	return app.Browser(client, cookie)
}

func requireNoCookie(t *testing.T, response *testkit.Response) {
	t.Helper()
	if cookies := response.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("unexpected cookies: %v", cookies)
	}
}

func requireCleared(t *testing.T, app *testkit.App, response *testkit.Response) {
	t.Helper()
	if cookie := app.SessionCookie("app", response); cookie == nil || cookie.MaxAge >= 0 {
		t.Fatalf("the dead cookie was not cleared: %v", response.Header().Values("Set-Cookie"))
	}
}

func webLogin(app *testkit.App, client, email, password string) *testkit.Response {
	return app.Browser(client).Post("/api/v1/login", map[string]any{"email": email, "password": password, "device": "browser"})
}

func signedInBrowser(t *testing.T, app *testkit.App, email, password string) *testkit.Client {
	t.Helper()
	return cookieClient(t, app, "app", webLogin(app, "app", email, password).Status(t, http.StatusOK))
}

func webVerify(app *testkit.App, email, code string, remember bool) *testkit.Response {
	return app.Browser("app").Post("/api/v1/verify-otp",
		map[string]any{"email": email, "otp": code, "device": "browser", "remember": remember})
}

func TestCookieSecondFactors(t *testing.T) {
	app := testkit.New(t)
	user := app.User(t)
	secret, codes := enrolTOTP(t, app, user)

	// The password alone gives no cookie; the code does.
	response := webLogin(app, "app", user.Email, testkit.Password).Status(t, http.StatusOK)
	requireNoCookie(t, response)
	requireNoCookie(t, webVerify(app, user.Email, "000000", false).Status(t, http.StatusBadRequest))
	response = webVerify(app, user.Email, testkit.TOTP(t, secret, 0), true).Status(t, http.StatusOK)
	if age := response.Result().Cookies()[0].MaxAge; age < 29*24*60*60 {
		t.Fatalf("MaxAge after a remembered two-step sign-in = %d", age)
	}
	cookieClient(t, app, "app", response).Get("/api/v1/user/profile").Status(t, http.StatusOK)

	// A recovery code.
	webLogin(app, "app", user.Email, testkit.Password).Status(t, http.StatusOK)
	cookieClient(t, app, "app", webVerify(app, user.Email, codes[0], false).Status(t, http.StatusOK)).
		Get("/api/v1/user/profile").Status(t, http.StatusOK)

	// Another site cannot finish the second step.
	webLogin(app, "app", user.Email, testkit.Password).Status(t, http.StatusOK)
	requireNoCookie(t, app.Browser("app").Header("Sec-Fetch-Site", "cross-site").Post("/api/v1/verify-otp",
		map[string]any{"email": user.Email, "otp": codes[1], "device": "browser"}).Status(t, http.StatusForbidden))

	// The dashboard's second step.
	webLogin(app, "dashboard", user.Email, testkit.Password).Status(t, http.StatusOK)
	response = app.Browser("dashboard").Post("/api/v1/verify-otp",
		map[string]any{"email": user.Email, "otp": codes[2], "device": "dev-dashboard"}).Status(t, http.StatusOK)
	cookieClient(t, app, "dashboard", response).Get("/api/v1/user/profile").Status(t, http.StatusOK)

	// An e-mailed code.
	mailed := app.User(t)
	app.As(mailed).Post("/api/v1/two-factor", map[string]any{"method": "email", "password": testkit.Password}).Status(t, http.StatusOK)
	app.As(mailed).Post("/api/v1/two-factor/confirm",
		map[string]any{"code": cachedCode(t, app, "2fa:enrol:"+strconv.FormatInt(mailed.ID, 10))}).Status(t, http.StatusOK)
	requireNoCookie(t, webLogin(app, "app", mailed.Email, testkit.Password).Status(t, http.StatusOK))
	cookieClient(t, app, "app", webVerify(app, mailed.Email, cachedCode(t, app, authn.OTPKey(mailed.ID)), false).Status(t, http.StatusOK)).
		Get("/api/v1/user/profile").Status(t, http.StatusOK)
}

func TestCookieSignInWithTheOTPSetting(t *testing.T) {
	t.Setenv("AUTH_OTP_ENABLED", "true")
	app := testkit.New(t)
	var userID int64
	email := "otp@acme.test"
	if err := app.Pool.QueryRow(context.Background(), `INSERT INTO users (name, email, password, tenant_id, is_active, email_verified_at)
		SELECT 'Otp', $1, password, $2, 1, now() FROM users WHERE id = 1 RETURNING id`, email, testkit.DefaultTenant).Scan(&userID); err != nil {
		t.Fatal(err)
	}

	requireNoCookie(t, webLogin(app, "app", email, testkit.Password).Status(t, http.StatusOK))
	cookieClient(t, app, "app", webVerify(app, email, cachedCode(t, app, authn.OTPKey(userID)), false).Status(t, http.StatusOK)).
		Get("/api/v1/two-factor").Status(t, http.StatusOK)
}

func TestCookieAfterSignUpAndInvitation(t *testing.T) {
	app := testkit.New(t)

	// Sign-up, verify the address, sign in.
	app.Browser("app").Post("/api/v1/signup", map[string]any{
		"name": "Nadia Islam", "email": "owner@acme.test", "password": "a long passphrase",
		"organization_name": "Acme Digital", "phone": "+8801711000001", "accept_terms": true,
	}).Status(t, http.StatusAccepted)
	requireNoCookie(t, webLogin(app, "app", "owner@acme.test", "a long passphrase").Status(t, http.StatusForbidden))
	app.Browser("app").Post("/api/v1/email/verify",
		map[string]any{"token": linkToken(t, app, "email-verify")}).Status(t, http.StatusOK)
	signedInBrowser(t, app, "owner@acme.test", "a long passphrase").Get("/api/v1/onboarding").Status(t, http.StatusOK)

	// Invitation: the member chooses a password, then signs in.
	admin := app.User(t)
	inviteUser(t, app, admin, "member@acme.test")
	token := invitationToken(t, app)
	requireNoCookie(t, app.Browser("app").Post("/api/v1/invitation/accept", map[string]any{
		"email": "member@acme.test", "token": token, "password": newPassword, "password_confirmation": newPassword,
	}).Status(t, http.StatusOK))
	signedInBrowser(t, app, "member@acme.test", newPassword).Get("/api/v1/user/profile").Status(t, http.StatusOK)
}

func linkToken(t *testing.T, app *testkit.App, template string) string {
	t.Helper()
	link, _ := app.Queued(t, template)["link"].(string)
	return queryParam(t, link, "token")
}

func TestCookieSessionsEndWithTheAccountChanges(t *testing.T) {
	app := testkit.New(t)

	// Forgotten password: resetting it ends the cookie session.
	reset := app.User(t)
	browser := signedInBrowser(t, app, reset.Email, testkit.Password)
	app.Browser("app").Post("/api/v1/forgot-password", map[string]any{"email": reset.Email}).Status(t, http.StatusOK)
	app.Browser("app").Post("/api/v1/reset-password", map[string]any{
		"email": reset.Email, "token": linkToken(t, app, authn.TemplatePasswordReset),
		"password": newPassword, "password_confirmation": newPassword,
	}).Status(t, http.StatusOK)
	requireCleared(t, app, browser.Get("/api/v1/user/profile").Status(t, http.StatusUnauthorized))
	signedInBrowser(t, app, reset.Email, newPassword)

	// Changing your own password keeps this browser and ends the others.
	change := app.User(t)
	current, other := signedInBrowser(t, app, change.Email, testkit.Password), signedInBrowser(t, app, change.Email, testkit.Password)
	current.Post("/api/v1/user/profile/change-password",
		map[string]any{"current_password": testkit.Password, "password": newPassword}).Status(t, http.StatusOK)
	current.Get("/api/v1/user/profile").Status(t, http.StatusOK)
	other.Get("/api/v1/user/profile").Status(t, http.StatusUnauthorized)

	// Changing your e-mail address ends every session.
	moving := app.User(t)
	browser = signedInBrowser(t, app, moving.Email, testkit.Password)
	browser.Post("/api/v1/user/profile/change-email",
		map[string]any{"password": testkit.Password, "email": "moved@acme.test"}).Status(t, http.StatusAccepted)
	app.Browser("app").Post("/api/v1/email/change/confirm",
		map[string]any{"token": linkToken(t, app, authn.TemplateEmailChange)}).Status(t, http.StatusOK)
	requireCleared(t, app, browser.Get("/api/v1/user/profile").Status(t, http.StatusUnauthorized))

	// Asking for account deletion signs out.
	leaving := app.User(t)
	browser = signedInBrowser(t, app, leaving.Email, testkit.Password)
	browser.Post("/api/v1/user/privacy/deletion", map[string]any{"password": testkit.Password})
	browser.Get("/api/v1/user/profile").Status(t, http.StatusUnauthorized)

	// An admin sets a member's password, or deletes the member.
	admin := app.User(t)
	member := app.User(t)
	browser = signedInBrowser(t, app, member.Email, testkit.Password)
	app.As(admin).Post("/api/v1/user/change-password",
		map[string]any{"user_id": member.ID, "password": newPassword}).Status(t, http.StatusOK)
	browser.Get("/api/v1/user/profile").Status(t, http.StatusUnauthorized)
	browser = signedInBrowser(t, app, member.Email, newPassword)
	app.As(admin).Delete("/api/v1/user/"+strconv.FormatInt(member.ID, 10)).Status(t, http.StatusNoContent)
	requireCleared(t, app, browser.Get("/api/v1/user/profile").Status(t, http.StatusUnauthorized))

	// A deactivated account is refused at once.
	frozen := app.User(t)
	browser = signedInBrowser(t, app, frozen.Email, testkit.Password)
	if _, err := app.Pool.Exec(context.Background(), `UPDATE users SET is_active = 0 WHERE id = $1`, frozen.ID); err != nil {
		t.Fatal(err)
	}
	refused := browser.Get("/api/v1/user/profile")
	requireErrorCode(t, refused, http.StatusForbidden, "ACCOUNT_DEACTIVATED")
	requireCleared(t, app, refused)

	// An expired token is refused and its cookie removed.
	stale := app.User(t)
	browser = signedInBrowser(t, app, stale.Email, testkit.Password)
	if _, err := app.Pool.Exec(context.Background(),
		`UPDATE personal_access_tokens SET expires_at = now() - interval '1 minute' WHERE tokenable_id = $1`, stale.ID); err != nil {
		t.Fatal(err)
	}
	requireCleared(t, app, browser.Get("/api/v1/user/profile").Status(t, http.StatusUnauthorized))
}

func TestCookieSessionManagement(t *testing.T) {
	app := testkit.New(t)
	user := app.User(t)
	current := signedInBrowser(t, app, user.Email, testkit.Password)
	second := signedInBrowser(t, app, user.Email, testkit.Password)

	type session struct {
		ID      int64 `json:"id"`
		Current bool  `json:"current"`
	}
	var sessions []session
	current.Get("/api/v1/sessions").Status(t, http.StatusOK).Data(t, &sessions)
	var mine int64
	for _, s := range sessions {
		if s.Current {
			mine = s.ID
		}
	}
	if mine == 0 || len(sessions) < 3 {
		t.Fatalf("sessions = %+v, want this browser marked current among the others", sessions)
	}

	current.Post("/api/v1/sessions/revoke-others", nil).Status(t, http.StatusNoContent)
	current.Get("/api/v1/user/profile").Status(t, http.StatusOK)
	second.Get("/api/v1/user/profile").Status(t, http.StatusUnauthorized)

	// Turning two-factor off keeps this browser.
	enrolTOTP(t, app, &testkit.User{ID: user.ID, Email: user.Email, Token: app.Login(t, user.Email, testkit.Password)})
	current.Do(http.MethodDelete, "/api/v1/two-factor", map[string]any{"password": testkit.Password}).Status(t, http.StatusNoContent)
	current.Get("/api/v1/user/profile").Status(t, http.StatusOK)

	// Revoking the session you are on signs you out.
	current.Delete("/api/v1/sessions/"+strconv.FormatInt(mine, 10)).Status(t, http.StatusNoContent)
	current.Get("/api/v1/user/profile").Status(t, http.StatusUnauthorized)

	// Too many wrong passwords: locked, and no cookie.
	locked := app.User(t)
	var last *testkit.Response
	for range 6 {
		last = webLogin(app, "app", locked.Email, "wrong-password")
	}
	requireNoCookie(t, last.Status(t, http.StatusTooManyRequests))

	// Social sign-in is not configured: refused, and no cookie.
	requireNoCookie(t, app.Browser("app").Post("/api/v1/social/google/login",
		map[string]any{"id_token": "x", "device": "browser"}).Status(t, http.StatusNotFound))
}

// Staff acting as a user, the MCP connection list and the developer
// dashboard's session tools, all on cookies.
func TestCookieStaffAndDashboard(t *testing.T) {
	app := testkit.New(t)
	member := app.User(t)
	staff := signedInBrowser(t, app, "superadmin@ims.com", testkit.Password)

	var profile struct {
		ID int64 `json:"id"`
	}
	staff.Header("X-Acting-User", strconv.FormatInt(member.ID, 10)).Get("/api/v1/user/profile").
		Status(t, http.StatusOK).Data(t, &profile)
	if profile.ID != member.ID {
		t.Fatalf("acting profile id = %d, want %d", profile.ID, member.ID)
	}
	signedInBrowser(t, app, member.Email, testkit.Password).Get("/api/v1/user/connections").Status(t, http.StatusOK)

	dashboard := cookieClient(t, app, "dashboard",
		webLogin(app, "dashboard", "superadmin@ims.com", testkit.Password).Status(t, http.StatusOK))
	dashboard.Get("/dev/api/me").Status(t, http.StatusOK)
	other := signedInBrowser(t, app, member.Email, testkit.Password)
	dashboard.Delete("/dev/api/sessions").Status(t, http.StatusOK)
	dashboard.Get("/dev/api/me").Status(t, http.StatusOK) // the caller's own session is kept
	other.Get("/api/v1/user/profile").Status(t, http.StatusUnauthorized)

	// The app's cookie does not open the dashboard API under the dashboard name.
	app.Browser("dashboard").Get("/dev/api/me").Status(t, http.StatusUnauthorized)
}

func queryParam(t *testing.T, link, name string) string {
	t.Helper()
	parsed, err := url.Parse(link)
	if err != nil || parsed.Query().Get(name) == "" {
		t.Fatalf("link = %q", link)
	}
	return parsed.Query().Get(name)
}
