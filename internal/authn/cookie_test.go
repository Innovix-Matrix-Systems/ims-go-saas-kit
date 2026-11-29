package authn

import (
	"net/http/httptest"
	"testing"
)

func TestCookieSessionsCheck(t *testing.T) {
	sessions := &CookieSessions{enabled: true, appHost: "app.example.com"}
	for _, tc := range []struct {
		name, site, origin string
		allowed            bool
	}{
		{name: "no browser headers", allowed: true},
		{name: "same origin", site: "same-origin", allowed: true},
		{name: "same origin wins over Origin", site: "same-origin", origin: "https://other.example", allowed: true},
		{name: "sibling subdomain", site: "same-site"},
		{name: "another site", site: "cross-site"},
		{name: "typed address", site: "none"},
		{name: "request host", origin: "http://api.example.com", allowed: true},
		{name: "APP_URL host", origin: "https://APP.example.com", allowed: true},
		{name: "foreign Origin", origin: "https://evil.example"},
		{name: "opaque Origin", origin: "null"},
		{name: "another port", origin: "http://api.example.com:8081"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "http://api.example.com/api/v1/logout", nil)
			if tc.site != "" {
				r.Header.Set("Sec-Fetch-Site", tc.site)
			}
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if err := sessions.Check(r); (err == nil) != tc.allowed {
				t.Fatalf("Check() error = %v, want allowed = %v", err, tc.allowed)
			}
		})
	}
}

func TestCookiePrefix(t *testing.T) {
	for name, want := range map[string]string{
		"ims-go-saas-kit": "ims-go-saas-kit",
		"IMS Go SaaS":     "ims_go_saas",
		"shop-api":        "shop-api",
		"acme.app; x=\"1": "acme_app_x1",
		"":                "app",
		"গুপ্তকী":         "app",
	} {
		if got := cookiePrefix(name); got != want {
			t.Errorf("cookiePrefix(%q) = %q, want %q", name, got, want)
		}
	}
}
