package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestPortalSameOrigin checks the origin rule: https on the request host,
// case and the default port ignored, anything else refused
func TestPortalSameOrigin(t *testing.T) {
	for name, tc := range map[string]struct {
		host, origin, referer string
		ok                    bool
	}{
		"same":                {"portal.test", "https://portal.test", "", true},
		"case and port":       {"Portal.Test:443", "https://PORTAL.test", "", true},
		"other port":          {"portal.test:8443", "https://portal.test", "", false},
		"same other port":     {"portal.test:8443", "https://portal.test:8443", "", true},
		"http":                {"portal.test", "http://portal.test", "", false},
		"sibling":             {"portal.test", "https://lure.portal.test", "", false},
		"suffix":              {"portal.test", "https://portal.test.evil.test", "", false},
		"null":                {"portal.test", "null", "", false},
		"origin with path":    {"portal.test", "https://portal.test/x", "", false},
		"user info":           {"portal.test", "https://a@portal.test", "", false},
		"none":                {"portal.test", "", "", false},
		"referer":             {"portal.test", "", "https://portal.test/login/?a=b", true},
		"foreign referer":     {"portal.test", "", "https://evil.test/portal.test", false},
		"origin wins":         {"portal.test", "https://evil.test", "https://portal.test/", false},
		"empty request host":  {"", "https://portal.test", "", false},
		"scheme relative ref": {"portal.test", "", "//portal.test/", false},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Host = tc.host
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if tc.referer != "" {
			r.Header.Set("Referer", tc.referer)
		}
		if got := portalSameOrigin(r); got != tc.ok {
			t.Errorf("%s: got %v, want %v", name, got, tc.ok)
		}
	}
}

// TestPortalHeaderExempt checks only GET of the navigation routes, of a
// company SSO callback, of a campaign preview and of a single branding image skip the X-Portal header
func TestPortalHeaderExempt(t *testing.T) {
	for name, tc := range map[string]struct {
		method, path string
		ok           bool
	}{
		"sso login":           {http.MethodGet, "/api/portal/v1/sso/login", true},
		"sso callback":        {http.MethodGet, "/api/portal/v1/sso/callback/c", true},
		"sso callback POST":   {http.MethodPost, "/api/portal/v1/sso/callback/c", false},
		"sso callback no id":  {http.MethodGet, "/api/portal/v1/sso/callback", false},
		"sso callback slash":  {http.MethodGet, "/api/portal/v1/sso/callback/", false},
		"sso callback deeper": {http.MethodGet, "/api/portal/v1/sso/callback/c/x", false},
		"branding image":      {http.MethodGet, "/api/portal/v1/branding/image/login-logo", true},
		"sso login POST":      {http.MethodPost, "/api/portal/v1/sso/login", false},
		"image POST":          {http.MethodPost, "/api/portal/v1/branding/image/login-logo", false},
		"image deeper":        {http.MethodGet, "/api/portal/v1/branding/image/a/b", false},
		"image prefix only":   {http.MethodGet, "/api/portal/v1/branding/image/", false},
		"branding":            {http.MethodGet, "/api/portal/v1/branding", false},
		"session":             {http.MethodGet, "/api/portal/v1/session", false},
		"sso login with more": {http.MethodGet, "/api/portal/v1/sso/login/x", false},
		"campaign preview":    {http.MethodGet, "/api/portal/v1/campaigns/c/details/0-email", true},
		"preview POST":        {http.MethodPost, "/api/portal/v1/campaigns/c/details/0-email", false},
		"campaign details":    {http.MethodGet, "/api/portal/v1/campaigns/c/details", false},
		"preview deeper":      {http.MethodGet, "/api/portal/v1/campaigns/c/details/0-email/x", false},
		"preview no key":      {http.MethodGet, "/api/portal/v1/campaigns/c/details/", false},
		"campaign timeline":   {http.MethodGet, "/api/portal/v1/campaigns/c/timeline/x", false},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		if got := portalHeaderExempt(r); got != tc.ok {
			t.Errorf("%s: got %v, want %v", name, got, tc.ok)
		}
	}
}
