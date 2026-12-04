package proxy

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/service"
	"github.com/phishingclub/phishingclub/utils"
	"go.uber.org/zap"
)

// newTestHandler returns a handler with a no-op logger so functions that log on
// their error paths can be exercised without a nil logger panic.
func newTestHandler() *ProxyHandler {
	return &ProxyHandler{logger: zap.NewNop().Sugar()}
}

const (
	testOriginalHost = "login.microsoftonline.com"
	testPhishHost    = "login.phish.example.com"
)

func testHostConfig() map[string]service.ProxyServiceDomainConfig {
	return map[string]service.ProxyServiceDomainConfig{
		testOriginalHost: {To: testPhishHost},
	}
}

// patchUrls maps the upstream host to the phishing host toward the browser and
// back to the upstream host toward the upstream server
func TestPatchUrls(t *testing.T) {
	m := &ProxyHandler{}
	phish := "https://" + testPhishHost + "/oauth2/authorize?scope=openid"
	original := "https://" + testOriginalHost + "/oauth2/authorize?scope=openid"
	for _, tc := range []struct {
		name      string
		in, want  string
		direction int
	}{
		{"reverse", phish, original, CONVERT_TO_ORIGINAL_URLS},
		{"forward", original, phish, CONVERT_TO_PHISHING_URLS},
	} {
		if got := string(m.patchUrls(testHostConfig(), []byte(tc.in), tc.direction)); got != tc.want {
			t.Fatalf("%s\n got: %s\nwant: %s", tc.name, got, tc.want)
		}
	}
}

// A request without a session must still reverse the phishing host embedded in
// a query parameter such as redirect_uri, so the phishing domain is not sent to
// the upstream server.
func TestPatchQueryParameters_ReverseMapsRedirectURI(t *testing.T) {
	m := &ProxyHandler{}
	reqCtx := &RequestContext{ConfigMap: testHostConfig()}

	req, err := http.NewRequest(
		http.MethodGet,
		"https://"+testPhishHost+"/authorize?client_id=abc&redirect_uri=https%3A%2F%2F"+testPhishHost+"%2Fcb",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	m.patchQueryParametersWithContext(req, reqCtx)

	got := req.URL.Query().Get("redirect_uri")
	want := "https://" + testOriginalHost + "/cb"
	if got != want {
		t.Fatalf("redirect_uri not reverse mapped\n got: %s\nwant: %s", got, want)
	}
	if cid := req.URL.Query().Get("client_id"); cid != "abc" {
		t.Fatalf("unrelated parameter altered: client_id=%s", cid)
	}
}

// With no mapping the query patch is a safe no-op and must not panic. This
// documents that populating the mapping is what enables the reverse map.
func TestPatchQueryParameters_EmptyConfigIsNoOp(t *testing.T) {
	m := &ProxyHandler{}
	reqCtx := &RequestContext{}

	req, err := http.NewRequest(
		http.MethodGet,
		"https://"+testPhishHost+"/authorize?redirect_uri=https%3A%2F%2F"+testPhishHost+"%2Fcb",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	m.patchQueryParametersWithContext(req, reqCtx)

	if got := req.URL.Query().Get("redirect_uri"); got != "https://"+testPhishHost+"/cb" {
		t.Fatalf("unexpected rewrite with empty config: %s", got)
	}
}

// normalizeRequestHeaders must reverse the phishing host in the Origin and
// Referer headers, so the phishing domain is not leaked to the upstream server.
func TestNormalizeRequestHeaders_ReverseMapsOriginAndReferer(t *testing.T) {
	m := &ProxyHandler{}

	session := &service.ProxySession{}
	for host, cfg := range testHostConfig() {
		session.Config.Store(host, cfg)
	}

	req, err := http.NewRequest(http.MethodGet, "https://"+testPhishHost+"/authorize", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "https://"+testPhishHost)
	req.Header.Set("Referer", "https://"+testPhishHost+"/foo")

	m.normalizeRequestHeaders(req, session)

	if got, want := req.Header.Get("Origin"), "https://"+testOriginalHost; got != want {
		t.Fatalf("Origin not reverse mapped\n got: %s\nwant: %s", got, want)
	}
	if got, want := req.Header.Get("Referer"), "https://"+testOriginalHost+"/foo"; got != want {
		t.Fatalf("Referer not reverse mapped\n got: %s\nwant: %s", got, want)
	}
}

// --- multi host upstream cookie rewriting ---

// multiHostConfig maps two upstream hosts to two phishing hosts, mirroring an
// AiTM flow that spans more than one upstream login server.
func multiHostConfig() map[string]service.ProxyServiceDomainConfig {
	return map[string]service.ProxyServiceDomainConfig{
		"login.microsoftonline.com": {To: "login.phish.example.com"},
		"login.live.com":            {To: "live.phish.example.com"},
	}
}

func newCookieResponse(t *testing.T, setCookies ...string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "https://login.phish.example.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp := &http.Response{Header: make(http.Header), Request: req}
	for _, sc := range setCookies {
		resp.Header.Add("Set-Cookie", sc)
	}
	return resp
}

// cookieDomain returns the Domain of the named cookie without a leading dot.
func cookieDomain(t *testing.T, resp *http.Response, name string) string {
	t.Helper()
	for _, ck := range resp.Cookies() {
		if ck.Name == name {
			return strings.TrimPrefix(ck.Domain, ".")
		}
	}
	t.Fatalf("cookie %q not found in response", name)
	return ""
}

// A Set-Cookie from any upstream host must be rewritten to that host's phishing
// counterpart using the full host mapping, else the browser on the phishing
// domain drops it. With no full mapping the primary target to phish pair is
// used.
func TestProcessCookiesForPhishingDomain(t *testing.T) {
	m := &ProxyHandler{}
	for _, tc := range []struct {
		name      string
		configMap map[string]service.ProxyServiceDomainConfig
		cookie    string
		want      string
	}{
		{"secondary host", multiHostConfig(), "ESTSAUTH=abc; Domain=login.live.com; Path=/; Secure", "live.phish.example.com"},
		{"primary host", multiHostConfig(), "ESTSAUTH=xyz; Domain=login.microsoftonline.com; Path=/; Secure", "login.phish.example.com"},
		{"no config map", nil, "ESTSAUTH=xyz; Domain=login.microsoftonline.com; Path=/; Secure", "login.phish.example.com"},
	} {
		reqCtx := &RequestContext{
			TargetDomain: "login.microsoftonline.com",
			PhishDomain:  "login.phish.example.com",
			ConfigMap:    tc.configMap,
		}
		resp := newCookieResponse(t, tc.cookie)
		m.processCookiesForPhishingDomainWithContext(resp, reqCtx)
		if got := cookieDomain(t, resp, "ESTSAUTH"); got != tc.want {
			t.Fatalf("%s cookie domain\n got: %s\nwant: %s", tc.name, got, tc.want)
		}
	}
}

// --- registrable domain for the session cookie ---

// extractTopLevelDomain must return the registrable domain so the session
// cookie is scoped correctly. The naive last two labels approach breaks for
// multi label public suffixes such as co.uk, for IP hosts and for hosts that
// carry a port.
func TestExtractTopLevelDomain(t *testing.T) {
	m := &ProxyHandler{}

	cases := []struct {
		name string
		in   string
		want string
	}{
		{"simple com", "login.evilcorp.com", "evilcorp.com"},
		{"two label", "evilcorp.com", "evilcorp.com"},
		{"deep subdomain com", "a.b.c.evilcorp.com", "evilcorp.com"},
		{"dev test tld", "login.proxysaurous.test", "proxysaurous.test"},
		{"single label", "localhost", "localhost"},
		{"multi label suffix", "login.evilcorp.co.uk", "evilcorp.co.uk"},
		{"deep multi label suffix", "a.b.evilcorp.co.uk", "evilcorp.co.uk"},
		{"ip address", "127.0.0.1", "127.0.0.1"},
		{"host with port", "login.evilcorp.com:8443", "evilcorp.com"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := m.extractTopLevelDomain(tc.in); got != tc.want {
				t.Fatalf("extractTopLevelDomain(%q)\n got: %s\nwant: %s", tc.in, got, tc.want)
			}
		})
	}
}

// --- host mapping ---

func TestBuildHostMapping_Directions(t *testing.T) {
	m := &ProxyHandler{}
	cfg := map[string]service.ProxyServiceDomainConfig{
		"login.microsoftonline.com": {To: "login.phish.example.com"},
		"empty.example.com":         {To: ""}, // no phish target, must be skipped
	}

	rev, revHosts := m.buildHostMapping(cfg, CONVERT_TO_ORIGINAL_URLS)
	if rev["login.phish.example.com"] != "login.microsoftonline.com" {
		t.Fatalf("reverse mapping wrong: %v", rev)
	}

	fwd, _ := m.buildHostMapping(cfg, CONVERT_TO_PHISHING_URLS)
	if fwd["login.microsoftonline.com"] != "login.phish.example.com" {
		t.Fatalf("forward mapping wrong: %v", fwd)
	}

	if len(revHosts) != 1 {
		t.Fatalf("entry with empty To must be skipped, got hosts: %v", revHosts)
	}
}

func TestReplaceHostWithPhished(t *testing.T) {
	m := &ProxyHandler{}
	cfg := testHostConfig()

	if got := m.replaceHostWithPhished(testOriginalHost, cfg); got != testPhishHost {
		t.Fatalf("exact match\n got: %s\nwant: %s", got, testPhishHost)
	}
	if got := m.replaceHostWithPhished("foo."+testOriginalHost, cfg); got != "foo."+testPhishHost {
		t.Fatalf("subdomain match\n got: %s\nwant: foo.%s", got, testPhishHost)
	}
	if got := m.replaceHostWithPhished("unrelated.example.org", cfg); got != "" {
		t.Fatalf("no match must return empty, got: %s", got)
	}
}

func TestReplaceHostWithOriginal(t *testing.T) {
	m := &ProxyHandler{}
	cfg := testHostConfig()

	if got := m.replaceHostWithOriginal(testPhishHost, cfg); got != testOriginalHost {
		t.Fatalf("reverse host\n got: %s\nwant: %s", got, testOriginalHost)
	}
	if got := m.replaceHostWithOriginal("nomatch.example.org", cfg); got != "" {
		t.Fatalf("no match must return empty, got: %s", got)
	}
}

// --- content gates ---

func TestShouldProcessContent(t *testing.T) {
	m := &ProxyHandler{}
	process := []string{
		"text/html", "application/javascript", "application/x-javascript",
		"text/javascript", "text/css", "application/json; charset=utf-8",
	}
	for _, ct := range process {
		if !m.shouldProcessContent(ct) {
			t.Errorf("expected %q to be processed", ct)
		}
	}
	skip := []string{"image/png", "application/octet-stream", "font/woff2", ""}
	for _, ct := range skip {
		if m.shouldProcessContent(ct) {
			t.Errorf("expected %q to be skipped", ct)
		}
	}
}

func TestShouldCacheControlContent(t *testing.T) {
	m := &ProxyHandler{}
	yes := []string{"text/html", "application/javascript", "application/json"}
	for _, ct := range yes {
		if !m.shouldCacheControlContent(ct) {
			t.Errorf("expected cache control for %q", ct)
		}
	}
	// css is processed for rewriting but is not cache control managed
	no := []string{"text/css", "image/png", ""}
	for _, ct := range no {
		if m.shouldCacheControlContent(ct) {
			t.Errorf("expected no cache control for %q", ct)
		}
	}
}

// --- cookie helpers ---

// a secure cookie becomes SameSite=None and a non secure default one Lax
func TestAdjustCookieSettings(t *testing.T) {
	m := &ProxyHandler{}
	for _, tc := range []struct {
		cookie *http.Cookie
		want   http.SameSite
	}{
		{&http.Cookie{Name: "a", Secure: true}, http.SameSiteNoneMode},
		{&http.Cookie{Name: "a", SameSite: http.SameSiteDefaultMode}, http.SameSiteLaxMode},
	} {
		secure := tc.cookie.Secure
		m.adjustCookieSettings(tc.cookie, nil, nil)
		if tc.cookie.SameSite != tc.want {
			t.Fatalf("secure %v: SameSite %v, want %v", secure, tc.cookie.SameSite, tc.want)
		}
	}
}

func TestStripCookieDomainPort(t *testing.T) {
	if got := stripCookieDomainPort("login.example.com:8443"); got != "login.example.com" {
		t.Fatalf("port must be stripped, got %s", got)
	}
	if got := stripCookieDomainPort("login.example.com"); got != "login.example.com" {
		t.Fatalf("host without port unchanged, got %s", got)
	}
}

// --- config helpers ---

func TestBuildSessionConfig(t *testing.T) {
	m := &ProxyHandler{}
	pc := &service.ProxyServiceConfigYAML{
		Hosts: map[string]*service.ProxyServiceDomainConfig{
			"login.live.com": {To: "live.phish.example.com"},
		},
		Global: &service.ProxyServiceRules{
			Capture: []service.ProxyServiceCaptureRule{{Name: "creds"}},
		},
	}

	cfg := m.buildSessionConfig(testOriginalHost, testPhishHost, pc)

	if cfg[testOriginalHost].To != testPhishHost {
		t.Fatalf("primary target to phish mapping missing: %v", cfg[testOriginalHost])
	}
	if cfg["login.live.com"].To != "live.phish.example.com" {
		t.Fatalf("secondary host not merged: %v", cfg["login.live.com"])
	}
	if len(cfg[testOriginalHost].Capture) != 1 {
		t.Fatalf("global capture must be appended to the primary target, got %d", len(cfg[testOriginalHost].Capture))
	}
}

func TestSetProxyConfigDefaults(t *testing.T) {
	m := &ProxyHandler{}
	cfg := &service.ProxyServiceConfigYAML{
		Hosts: map[string]*service.ProxyServiceDomainConfig{
			testOriginalHost: {
				To:       testPhishHost,
				Capture:  []service.ProxyServiceCaptureRule{{Name: "creds"}},
				Response: []service.ProxyServiceResponseRule{{}},
				Access:   &service.ProxyServiceAccessControl{},
			},
		},
	}

	m.setProxyConfigDefaults(cfg)

	if cfg.Version != "0.0" {
		t.Errorf("version default\n got: %s\nwant: 0.0", cfg.Version)
	}
	hc := cfg.Hosts[testOriginalHost]
	if hc.Capture[0].Required == nil || !*hc.Capture[0].Required {
		t.Error("capture Required must default to true")
	}
	if hc.Response[0].Status != 200 {
		t.Errorf("response status default\n got: %d\nwant: 200", hc.Response[0].Status)
	}
	if hc.Access.Mode != "private" {
		t.Errorf("access mode default\n got: %s\nwant: private", hc.Access.Mode)
	}
	if hc.Access.OnDeny != "404" {
		t.Errorf("private on_deny default\n got: %s\nwant: 404", hc.Access.OnDeny)
	}
}

func TestParseProxyConfig_ValidAndInvalid(t *testing.T) {
	m := &ProxyHandler{}

	valid := testOriginalHost + ":\n  to: " + testPhishHost + "\n"
	cfg, err := m.parseProxyConfig(valid)
	if err != nil {
		t.Fatalf("valid config must parse: %v", err)
	}
	if cfg.Hosts[testOriginalHost] == nil || cfg.Hosts[testOriginalHost].To != testPhishHost {
		t.Fatalf("inline host not parsed: %v", cfg.Hosts)
	}

	if _, err := m.parseProxyConfig("- a\n- b\n"); err == nil {
		t.Fatal("a yaml sequence must fail to parse into the config struct")
	}
}

// --- capture: json path ---

func TestParseJSONPath(t *testing.T) {
	m := &ProxyHandler{}

	got := m.parseJSONPath("user.tokens[1].id")
	want := []jsonPathPart{
		{isArray: false, key: "user"},
		{isArray: false, key: "tokens"},
		{isArray: true, index: 1},
		{isArray: false, key: "id"},
	}
	if len(got) != len(want) {
		t.Fatalf("parts length\n got: %v\nwant: %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("part %d\n got: %+v\nwant: %+v", i, got[i], want[i])
		}
	}
}

func TestExtractJSONPath(t *testing.T) {
	m := &ProxyHandler{}
	data := map[string]interface{}{
		"user":   map[string]interface{}{"name": "alice"},
		"tokens": []interface{}{"t0", "t1"},
	}

	cases := []struct {
		path string
		want string
	}{
		{"user.name", "alice"},
		{"tokens[1]", "t1"},
		{"tokens[5]", ""}, // out of range
		{"user.age", ""},  // missing key
		{"missing", ""},   // missing top level
		{"", ""},          // empty path
	}
	for _, tc := range cases {
		if got := m.extractJSONPath(data, tc.path); got != tc.want {
			t.Errorf("extractJSONPath(%q)\n got: %s\nwant: %s", tc.path, got, tc.want)
		}
	}
}

func TestJSONValueToString(t *testing.T) {
	m := &ProxyHandler{}
	if got := m.jsonValueToString("x"); got != "x" {
		t.Errorf("string: got %s", got)
	}
	if got := m.jsonValueToString(float64(42)); got != "42" {
		t.Errorf("float whole: got %s", got)
	}
	if got := m.jsonValueToString(float64(3.5)); got != "3.5" {
		t.Errorf("float frac: got %s", got)
	}
	if got := m.jsonValueToString(true); got != "true" {
		t.Errorf("bool: got %s", got)
	}
	if got := m.jsonValueToString(nil); got != "" {
		t.Errorf("nil: got %s", got)
	}
	if got := m.jsonValueToString(map[string]interface{}{"a": "b"}); got != `{"a":"b"}` {
		t.Errorf("complex: got %s", got)
	}
}

// --- capture: rule matching ---

func TestMatchesPath(t *testing.T) {
	m := &ProxyHandler{}

	// nil PathRe matches anything
	req, _ := http.NewRequest(http.MethodGet, "https://x/anything", nil)
	if !m.matchesPath(service.ProxyServiceCaptureRule{}, req) {
		t.Error("nil PathRe must match")
	}

	rule := service.ProxyServiceCaptureRule{PathRe: regexp.MustCompile("^/login")}
	loginReq, _ := http.NewRequest(http.MethodGet, "https://x/login", nil)
	if !m.matchesPath(rule, loginReq) {
		t.Error("expected /login to match ^/login")
	}
	otherReq, _ := http.NewRequest(http.MethodGet, "https://x/other", nil)
	if m.matchesPath(rule, otherReq) {
		t.Error("expected /other not to match ^/login")
	}

	// empty path is normalized to /
	rootRule := service.ProxyServiceCaptureRule{PathRe: regexp.MustCompile("^/$")}
	emptyReq := &http.Request{URL: &url.URL{Path: ""}}
	if !m.matchesPath(rootRule, emptyReq) {
		t.Error("empty path must normalize to / and match ^/$")
	}
}

func TestShouldApplyCaptureRule(t *testing.T) {
	m := &ProxyHandler{}
	req, _ := http.NewRequest(http.MethodPost, "https://x/login", nil)

	// engine cookie is owned by the cookie path and never applies here
	if m.shouldApplyCaptureRule(service.ProxyServiceCaptureRule{Engine: "cookie"}, "request_body", req) {
		t.Error("engine cookie must not apply in the text pipeline")
	}
	// From mismatch
	if m.shouldApplyCaptureRule(service.ProxyServiceCaptureRule{From: "response_body"}, "request_body", req) {
		t.Error("From mismatch must not apply")
	}
	// From any applies
	if !m.shouldApplyCaptureRule(service.ProxyServiceCaptureRule{From: "any"}, "request_body", req) {
		t.Error("From any must apply")
	}
	// method mismatch
	if m.shouldApplyCaptureRule(service.ProxyServiceCaptureRule{Method: http.MethodGet}, "request_body", req) {
		t.Error("method mismatch must not apply")
	}
	// no constraints applies
	if !m.shouldApplyCaptureRule(service.ProxyServiceCaptureRule{}, "request_body", req) {
		t.Error("unconstrained rule must apply")
	}
}

func TestShouldProcessResponseBodyCapture(t *testing.T) {
	m := &ProxyHandler{}
	req, _ := http.NewRequest(http.MethodGet, "https://x/callback", nil)

	if m.shouldProcessResponseBodyCapture(service.ProxyServiceCaptureRule{Engine: "cookie"}, req) {
		t.Error("engine cookie must not process in response body pipeline")
	}
	// path based rule matching the request path
	pathRule := service.ProxyServiceCaptureRule{Path: "^/callback", PathRe: regexp.MustCompile("^/callback")}
	if !m.shouldProcessResponseBodyCapture(pathRule, req) {
		t.Error("path based rule matching the path must process")
	}
	// plain response body rule
	if !m.shouldProcessResponseBodyCapture(service.ProxyServiceCaptureRule{From: "response_body"}, req) {
		t.Error("response_body rule must process")
	}
}

// --- capture: extractors ---

func TestCaptureFromURLEncoded(t *testing.T) {
	m := &ProxyHandler{}
	rule := service.ProxyServiceCaptureRule{Name: "creds", Find: []string{"username", "password"}}

	got := m.captureFromURLEncoded("username=alice&password=secret&other=x", rule, nil, nil, "request_body")
	if got == nil {
		t.Fatal("expected a capture result")
	}
	if got["username"] != "alice" || got["password"] != "secret" {
		t.Fatalf("wrong fields captured: %v", got)
	}
	if got["capture_name"] != "creds" {
		t.Errorf("capture_name missing: %v", got)
	}
	if _, ok := got["other"]; ok {
		t.Error("unlisted field must not be captured")
	}

	// nothing matches
	if got := m.captureFromURLEncoded("foo=bar", rule, nil, nil, "request_body"); got != nil {
		t.Errorf("no matching field must return nil, got: %v", got)
	}
}

func TestCaptureFromJSON(t *testing.T) {
	m := newTestHandler()
	rule := service.ProxyServiceCaptureRule{Name: "creds", Find: []string{"user.name", "token"}}

	got := m.captureFromJSON(`{"user":{"name":"alice"},"token":"abc"}`, rule, nil, nil, "request_body")
	if got == nil || got["user.name"] != "alice" || got["token"] != "abc" {
		t.Fatalf("wrong json capture: %v", got)
	}

	// invalid json takes the logged error path and returns nil
	if got := m.captureFromJSON("{not json", rule, nil, nil, "request_body"); got != nil {
		t.Errorf("invalid json must return nil, got: %v", got)
	}
	// valid json without the fields
	if got := m.captureFromJSON(`{"unrelated":1}`, rule, nil, nil, "request_body"); got != nil {
		t.Errorf("no matching field must return nil, got: %v", got)
	}
}

func TestCaptureFromRegex(t *testing.T) {
	m := &ProxyHandler{}
	rule := service.ProxyServiceCaptureRule{Name: "tok", Find: "secret[0-9]+"}

	got, err := m.captureFromRegex("noise secret123 noise", rule, nil, nil, "response_body")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got["matched"] != "secret123" {
		t.Fatalf("wrong match: %v", got)
	}

	// no match returns nil map and nil error
	got, err = m.captureFromRegex("nothing here", rule, nil, nil, "response_body")
	if err != nil || got != nil {
		t.Fatalf("no match must return nil, nil; got %v, %v", got, err)
	}

	// invalid pattern returns an error
	bad := service.ProxyServiceCaptureRule{Name: "bad", Find: "[unclosed"}
	if _, err := m.captureFromRegex("x", bad, nil, nil, "response_body"); err == nil {
		t.Error("invalid regex must return an error")
	}
}

// --- access control ---

func TestGetClientIP(t *testing.T) {
	// no trusted proxies: forwarded headers are ignored
	m := &ProxyHandler{}
	req := &http.Request{Header: http.Header{}, RemoteAddr: "10.0.0.1:1"}
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 5.6.7.8")
	req.Header.Set("X-Real-IP", "9.9.9.9")
	if got := m.getClientIP(req); got != "10.0.0.1" {
		t.Errorf("untrusted xff\n got: %s\nwant: 10.0.0.1", got)
	}

	// trusted proxy: X-Forwarded-For first entry is used
	trusted := &ProxyHandler{ipTrust: utils.IPTrust{Proxies: []string{"10.0.0.0/8"}}}
	if got := trusted.getClientIP(req); got != "1.2.3.4" {
		t.Errorf("trusted xff\n got: %s\nwant: 1.2.3.4", got)
	}

	// trusted proxy: X-Real-IP used when no X-Forwarded-For
	req2 := &http.Request{Header: http.Header{}, RemoteAddr: "10.0.0.1:1"}
	req2.Header.Set("X-Real-IP", "9.9.9.9")
	if got := trusted.getClientIP(req2); got != "9.9.9.9" {
		t.Errorf("x-real-ip\n got: %s\nwant: 9.9.9.9", got)
	}

	// RemoteAddr with port is stripped
	if got := m.getClientIP(&http.Request{Header: http.Header{}, RemoteAddr: "10.0.0.1:5555"}); got != "10.0.0.1" {
		t.Errorf("remote addr with port\n got: %s\nwant: 10.0.0.1", got)
	}

	// RemoteAddr without port is returned as is
	if got := m.getClientIP(&http.Request{Header: http.Header{}, RemoteAddr: "10.0.0.1"}); got != "10.0.0.1" {
		t.Errorf("remote addr no port\n got: %s\nwant: 10.0.0.1", got)
	}
}

func TestCheckAccessRules(t *testing.T) {
	m := &ProxyHandler{}
	req, _ := http.NewRequest(http.MethodGet, "https://x/", nil)
	id := uuid.New()

	// nil access control allows everything
	if ok, _ := m.checkAccessRules("/", nil, false, &RequestContext{}, req); !ok {
		t.Error("nil access control must allow")
	}
	// public mode allows everything
	if ok, _ := m.checkAccessRules("/", &service.ProxyServiceAccessControl{Mode: "public"}, false, &RequestContext{}, req); !ok {
		t.Error("public mode must allow")
	}
	// private mode allows a lure request (has campaign recipient id)
	if ok, _ := m.checkAccessRules("/", &service.ProxyServiceAccessControl{Mode: "private"}, false, &RequestContext{CampaignRecipientID: &id}, req); !ok {
		t.Error("private mode must allow a lure request")
	}
	// private mode denies with the default action when there is no lure and no domain
	if ok, action := m.checkAccessRules("/", &service.ProxyServiceAccessControl{Mode: "private"}, false, &RequestContext{}, req); ok || action != "404" {
		t.Errorf("private deny default\n got ok=%v action=%s\nwant ok=false action=404", ok, action)
	}
	// private mode uses the configured on_deny action
	if ok, action := m.checkAccessRules("/", &service.ProxyServiceAccessControl{Mode: "private", OnDeny: "redirect:https://e.com"}, false, &RequestContext{}, req); ok || action != "redirect:https://e.com" {
		t.Errorf("private deny custom\n got ok=%v action=%s", ok, action)
	}
	// unknown mode falls back to allow
	if ok, _ := m.checkAccessRules("/", &service.ProxyServiceAccessControl{Mode: "weird"}, false, &RequestContext{}, req); !ok {
		t.Error("unknown mode must allow")
	}
}

func TestApplyDefaultPrivateMode(t *testing.T) {
	m := &ProxyHandler{}
	req, _ := http.NewRequest(http.MethodGet, "https://x/", nil)
	id := uuid.New()

	if ok, _ := m.applyDefaultPrivateMode(&RequestContext{CampaignRecipientID: &id}, req); !ok {
		t.Error("lure request must be allowed")
	}
	if ok, action := m.applyDefaultPrivateMode(&RequestContext{}, req); ok || action != "404" {
		t.Errorf("no lure must deny 404\n got ok=%v action=%s", ok, action)
	}
}

func TestEvaluatePathAccess(t *testing.T) {
	m := &ProxyHandler{}
	req, _ := http.NewRequest(http.MethodGet, "https://x/dashboard", nil)

	// domain specific rule (public) allows
	rcDomain := &RequestContext{
		Domain:      &database.Domain{},
		PhishDomain: testPhishHost,
		ProxyConfig: &service.ProxyServiceConfigYAML{
			Hosts: map[string]*service.ProxyServiceDomainConfig{
				testOriginalHost: {To: testPhishHost, Access: &service.ProxyServiceAccessControl{Mode: "public"}},
			},
		},
	}
	if ok, _ := m.evaluatePathAccess("/dashboard", rcDomain, false, req); !ok {
		t.Error("domain public rule must allow")
	}

	// no matching domain rule, global public allows
	rcGlobal := &RequestContext{
		ProxyConfig: &service.ProxyServiceConfigYAML{
			Global: &service.ProxyServiceRules{Access: &service.ProxyServiceAccessControl{Mode: "public"}},
		},
	}
	if ok, _ := m.evaluatePathAccess("/x", rcGlobal, false, req); !ok {
		t.Error("global public rule must allow")
	}

	// no configuration at all denies via default private mode
	if ok, action := m.evaluatePathAccess("/x", &RequestContext{}, false, req); ok || action != "404" {
		t.Errorf("no config must deny 404\n got ok=%v action=%s", ok, action)
	}
}

// --- forwarding rules ---

func TestCheckForwardInRules(t *testing.T) {
	m := &ProxyHandler{}
	req, _ := http.NewRequest(http.MethodGet, "https://x/api/data", nil)

	global := &service.ProxyServiceRules{Response: []service.ProxyServiceResponseRule{
		{Path: "^/api", PathRe: regexp.MustCompile("^/api"), Forward: true},
	}}
	if !m.checkForwardInGlobalRules(global, req) {
		t.Error("matching global rule with forward true must forward")
	}

	other, _ := http.NewRequest(http.MethodGet, "https://x/other", nil)
	if m.checkForwardInGlobalRules(global, other) {
		t.Error("non matching path must not forward")
	}
	if m.checkForwardInGlobalRules(nil, req) {
		t.Error("nil rules must not forward")
	}

	// a matching domain rule returns its own Forward value, not a constant
	domainForward := &service.ProxyServiceDomainConfig{Response: []service.ProxyServiceResponseRule{
		{Path: "^/api", PathRe: regexp.MustCompile("^/api"), Forward: true},
	}}
	if !m.checkForwardInDomainRules(domainForward, req) {
		t.Error("matching domain rule with forward true must forward")
	}
	domainNoForward := &service.ProxyServiceDomainConfig{Response: []service.ProxyServiceResponseRule{
		{Path: "^/api", PathRe: regexp.MustCompile("^/api"), Forward: false},
	}}
	if m.checkForwardInDomainRules(domainNoForward, req) {
		t.Error("matching domain rule with forward false must not forward")
	}
}

func TestRewriteRuleMatchesRequest(t *testing.T) {
	m := &ProxyHandler{}
	req, _ := http.NewRequest(http.MethodPost, "https://x/login", nil)

	// nil request matches only an unconstrained rule
	if !m.rewriteRuleMatchesRequest(service.ProxyServiceReplaceRule{}, nil) {
		t.Error("nil req, unconstrained rule must match")
	}
	if m.rewriteRuleMatchesRequest(service.ProxyServiceReplaceRule{Method: http.MethodGet}, nil) {
		t.Error("nil req with a method constraint must not match")
	}

	// method mismatch and case insensitive match
	if m.rewriteRuleMatchesRequest(service.ProxyServiceReplaceRule{Method: http.MethodGet}, req) {
		t.Error("method mismatch must not match")
	}
	if !m.rewriteRuleMatchesRequest(service.ProxyServiceReplaceRule{Method: "post"}, req) {
		t.Error("method match is case insensitive")
	}

	// path set but not compiled is skipped safely
	if m.rewriteRuleMatchesRequest(service.ProxyServiceReplaceRule{Path: "^/login"}, req) {
		t.Error("path without compiled regex must not match")
	}
	// compiled path match
	if !m.rewriteRuleMatchesRequest(service.ProxyServiceReplaceRule{Path: "^/login", PathRe: regexp.MustCompile("^/login")}, req) {
		t.Error("compiled path must match")
	}
	// unconstrained matches
	if !m.rewriteRuleMatchesRequest(service.ProxyServiceReplaceRule{}, req) {
		t.Error("unconstrained rule must match")
	}
}

// --- response header rewrites ---

func TestRemoveSecurityHeaders(t *testing.T) {
	m := &ProxyHandler{}
	resp := &http.Response{Header: http.Header{}}
	resp.Header.Set("Content-Security-Policy", "default-src 'self'")
	resp.Header.Set("Strict-Transport-Security", "max-age=63072000")
	resp.Header.Set("X-Frame-Options", "DENY")
	resp.Header.Set("Content-Type", "text/html")

	m.removeSecurityHeaders(resp)

	for _, h := range []string{"Content-Security-Policy", "Strict-Transport-Security", "X-Frame-Options"} {
		if resp.Header.Get(h) != "" {
			t.Errorf("%s must be removed", h)
		}
	}
	if resp.Header.Get("Content-Type") != "text/html" {
		t.Error("non security header must be kept")
	}
}

func TestRewriteLocationHeaderWithoutSession(t *testing.T) {
	m := &ProxyHandler{}
	cfg := testHostConfig()

	resp := &http.Response{Header: http.Header{}}
	resp.Header.Set("Location", "https://"+testOriginalHost+"/next")
	m.rewriteLocationHeaderWithoutSession(resp, cfg)
	if got, want := resp.Header.Get("Location"), "https://"+testPhishHost+"/next"; got != want {
		t.Errorf("location rewrite\n got: %s\nwant: %s", got, want)
	}

	// empty Location is a no-op
	resp2 := &http.Response{Header: http.Header{}}
	m.rewriteLocationHeaderWithoutSession(resp2, cfg)
	if resp2.Header.Get("Location") != "" {
		t.Error("empty location must stay empty")
	}

	// unmatched host stays unchanged
	resp3 := &http.Response{Header: http.Header{}}
	resp3.Header.Set("Location", "https://other.example.org/x")
	m.rewriteLocationHeaderWithoutSession(resp3, cfg)
	if resp3.Header.Get("Location") != "https://other.example.org/x" {
		t.Error("unmatched host must stay unchanged")
	}
}

func TestRewriteCORSHeaderWithoutSession(t *testing.T) {
	m := &ProxyHandler{}
	cfg := testHostConfig()

	// matched origin is rewritten and credentials are enabled
	resp := &http.Response{Header: http.Header{}}
	resp.Header.Set("Access-Control-Allow-Origin", "https://"+testOriginalHost)
	m.rewriteCORSHeaderWithoutSession(resp, cfg)
	if got, want := resp.Header.Get("Access-Control-Allow-Origin"), "https://"+testPhishHost; got != want {
		t.Errorf("cors origin rewrite\n got: %s\nwant: %s", got, want)
	}
	if resp.Header.Get("Access-Control-Allow-Credentials") != "true" {
		t.Error("credentials must be enabled for a specific origin")
	}

	// wildcard origin is left alone and does not enable credentials
	resp2 := &http.Response{Header: http.Header{}}
	resp2.Header.Set("Access-Control-Allow-Origin", "*")
	m.rewriteCORSHeaderWithoutSession(resp2, cfg)
	if resp2.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Error("wildcard origin must stay wildcard")
	}
	if resp2.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Error("wildcard origin must not enable credentials")
	}
}

// --- body rewrites and variables ---

func TestApplyRegexReplacement(t *testing.T) {
	m := newTestHandler()

	rule := service.ProxyServiceReplaceRule{Find: "foo", Replace: "bar"}
	if got := string(m.applyRegexReplacement([]byte("a foo b foo"), rule, "sid")); got != "a bar b bar" {
		t.Errorf("replacement\n got: %s\nwant: a bar b bar", got)
	}

	// no match returns the original body
	if got := string(m.applyRegexReplacement([]byte("nothing"), rule, "sid")); got != "nothing" {
		t.Errorf("no match must be unchanged, got: %s", got)
	}

	// invalid regex returns the body unchanged
	bad := service.ProxyServiceReplaceRule{Find: "[unclosed", Replace: "x"}
	if got := string(m.applyRegexReplacement([]byte("keep me"), bad, "sid")); got != "keep me" {
		t.Errorf("invalid regex must be unchanged, got: %s", got)
	}
}

func TestRewritePathsInContent(t *testing.T) {
	m := newTestHandler()

	// anchors are stripped so the pattern matches mid string
	rule := service.ProxyServiceURLRewriteRule{Find: "^/old/", Replace: "/new/"}
	if got := m.rewritePathsInContent(`<a href="/old/page">x</a>`, rule); got != `<a href="/new/page">x</a>` {
		t.Errorf("path rewrite\n got: %s", got)
	}

	// invalid regex returns the content unchanged
	bad := service.ProxyServiceURLRewriteRule{Find: "[unclosed", Replace: "y"}
	if got := m.rewritePathsInContent("keep", bad); got != "keep" {
		t.Errorf("invalid regex must be unchanged, got: %s", got)
	}
}

func TestInterpolateVariables(t *testing.T) {
	m := &ProxyHandler{}
	data := map[string]string{"FirstName": "Alice", "Email": "a@e.com"}

	// disabled context returns the input unchanged
	if got := m.interpolateVariables("Hi {{.FirstName}}", &VariablesContext{Enabled: false, Data: data}); got != "Hi {{.FirstName}}" {
		t.Error("disabled context must not interpolate")
	}
	// nil context returns the input unchanged
	if got := m.interpolateVariables("Hi {{.FirstName}}", nil); got != "Hi {{.FirstName}}" {
		t.Error("nil context must not interpolate")
	}
	// no template syntax returns the input unchanged
	if got := m.interpolateVariables("plain", &VariablesContext{Enabled: true, Data: data}); got != "plain" {
		t.Error("input without template syntax must be unchanged")
	}
	// with no allow list all known variables are replaced
	if got := m.interpolateVariables("Hi {{.FirstName}} <{{.Email}}>", &VariablesContext{Enabled: true, Data: data}); got != "Hi Alice <a@e.com>" {
		t.Errorf("all variables must interpolate, got: %s", got)
	}
	// an allow list restricts interpolation to the allowed variable
	ctx := &VariablesContext{
		Enabled: true,
		Data:    data,
		Config:  &service.ProxyServiceVariablesConfig{Enabled: true, Allowed: []string{"FirstName"}},
	}
	if got := m.interpolateVariables("Hi {{.FirstName}} <{{.Email}}>", ctx); got != "Hi Alice <{{.Email}}>" {
		t.Errorf("only allowed variable must interpolate, got: %s", got)
	}
}

// --- body decompression ---

func gzipBytes(t *testing.T, in []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(in); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func deflateBytes(t *testing.T, in []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w, err := flate.NewWriter(&b, flate.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(in); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func brotliBytes(t *testing.T, in []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := brotli.NewWriter(&b)
	if _, err := w.Write(in); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func zstdBytes(t *testing.T, in []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w, err := zstd.NewWriter(&b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(in); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func makeEncodedResponse(encoding string, body []byte) *http.Response {
	resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body))}
	if encoding != "" {
		resp.Header.Set("Content-Encoding", encoding)
	}
	return resp
}

func TestReadAndDecompressBody(t *testing.T) {
	m := newTestHandler()
	payload := []byte("hello world, hello world, hello world")

	cases := []struct {
		name     string
		encoding string
		body     []byte
	}{
		{"gzip", "gzip", gzipBytes(t, payload)},
		{"deflate", "deflate", deflateBytes(t, payload)},
		{"brotli", "br", brotliBytes(t, payload)},
		{"zstd", "zstd", zstdBytes(t, payload)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := makeEncodedResponse(tc.encoding, tc.body)
			got, wasCompressed, err := m.readAndDecompressBody(resp)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !wasCompressed {
				t.Error("must report the body was compressed")
			}
			if string(got) != string(payload) {
				t.Fatalf("decompressed body\n got: %s\nwant: %s", got, payload)
			}
		})
	}

	// no encoding is returned as is and reported not compressed
	resp := makeEncodedResponse("", payload)
	got, wasCompressed, err := m.readAndDecompressBody(resp)
	if err != nil || wasCompressed || string(got) != string(payload) {
		t.Fatalf("plain body\n got: %s was: %v err: %v", got, wasCompressed, err)
	}
}

func TestReadAndDecompressBody_InvalidEncodingErrorsAndRestoresBody(t *testing.T) {
	m := newTestHandler()

	// a non empty body that claims gzip but is not. this is reported as an
	// error, and the original bytes are put back on the response so the caller
	// can still forward it untouched for the client to decode natively.
	raw := []byte("not actually gzip")
	resp := makeEncodedResponse("gzip", raw)
	if _, _, err := m.readAndDecompressBody(resp); err == nil {
		t.Fatal("want an error for a body that does not match its Content-Encoding")
	}
	restored, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading restored body: %v", err)
	}
	if !bytes.Equal(restored, raw) {
		t.Fatalf("response body not restored for forwarding: got %q, want %q", restored, raw)
	}
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatal("Content-Encoding must stay intact so the client decodes natively")
	}
}

func TestReadAndDecompressBody_EmptyEncodedBody(t *testing.T) {
	m := newTestHandler()

	// a 302, 304 or 204 can carry a Content-Encoding header with an empty body.
	// this must not fail: the body is returned unchanged and not reported as
	// compressed, so the response forwards cleanly.
	resp := makeEncodedResponse("gzip", []byte{})
	got, wasCompressed, err := m.readAndDecompressBody(resp)
	if err != nil {
		t.Fatalf("empty encoded body must not error: %v", err)
	}
	if wasCompressed {
		t.Error("empty body must not be reported as compressed")
	}
	if len(got) != 0 {
		t.Errorf("body must stay empty, got %d bytes", len(got))
	}
}

func TestUpdateResponseBody_RecompressGzip(t *testing.T) {
	m := newTestHandler()
	payload := []byte("hello world round trip")

	resp := &http.Response{Header: http.Header{}}
	resp.Header.Set("Content-Encoding", "gzip")

	m.updateResponseBody(resp, payload, true)

	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Error("content-encoding must be kept when recompressing")
	}
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		t.Fatalf("body must be valid gzip: %v", err)
	}
	out, _ := io.ReadAll(gz)
	if string(out) != string(payload) {
		t.Fatalf("round trip mismatch\n got: %s\nwant: %s", out, payload)
	}
}

func TestUpdateResponseBody_UncompressedWhenEncodingRemoved(t *testing.T) {
	m := newTestHandler()
	payload := []byte("plain body")

	// wasCompressed is true but the encoding header was already removed, so the
	// body must be sent uncompressed with a matching content length
	resp := &http.Response{Header: http.Header{}}
	m.updateResponseBody(resp, payload, true)

	out, _ := io.ReadAll(resp.Body)
	if string(out) != string(payload) {
		t.Fatalf("body\n got: %s\nwant: %s", out, payload)
	}
	if resp.ContentLength != int64(len(payload)) {
		t.Errorf("content length\n got: %d\nwant: %d", resp.ContentLength, len(payload))
	}
	if resp.Header.Get("Content-Length") != strconv.Itoa(len(payload)) {
		t.Errorf("content-length header\n got: %s\nwant: %d", resp.Header.Get("Content-Length"), len(payload))
	}
}

func TestUpdateResponseBody_NotCompressedStripsEncoding(t *testing.T) {
	m := newTestHandler()
	payload := []byte("plain")

	resp := &http.Response{Header: http.Header{}}
	resp.Header.Set("Content-Encoding", "gzip") // stale header

	m.updateResponseBody(resp, payload, false)

	out, _ := io.ReadAll(resp.Body)
	if string(out) != string(payload) {
		t.Fatalf("body\n got: %s\nwant: %s", out, payload)
	}
	if resp.Header.Get("Content-Encoding") != "" {
		t.Error("stale content-encoding must be stripped for an uncompressed body")
	}
}

// TestCollectCookieCaptures_IncludesOptional verifies that an optional cookie
// capture is still gathered into the bundle once it has stored data, and that
// only required cookie captures are tracked for gating.
func TestCollectCookieCaptures_IncludesOptional(t *testing.T) {
	m := &ProxyHandler{}
	required := true
	optional := false
	session := &service.ProxySession{}
	session.Config.Store("phish.example", service.ProxyServiceDomainConfig{
		Capture: []service.ProxyServiceCaptureRule{
			{Name: "req_cookie", Engine: "cookie", Find: "SESSIONID", Required: &required},
			{Name: "opt_cookie", Engine: "cookie", Find: "TRUSTID", Required: &optional},
		},
	})
	// only required captures are registered in RequiredCaptures
	session.RequiredCaptures.Store("req_cookie", true)
	// both cookies were actually captured into the session
	session.CapturedData.Store("req_cookie", map[string]string{"name": "SESSIONID", "value": "a"})
	session.CapturedData.Store("opt_cookie", map[string]string{"name": "TRUSTID", "value": "b"})

	cookieCaptures, requiredCookieCaptures := m.collectCookieCaptures(session)

	if _, ok := cookieCaptures["opt_cookie"]; !ok {
		t.Error("optional cookie with data must be included in the bundle")
	}
	if _, ok := cookieCaptures["req_cookie"]; !ok {
		t.Error("required cookie with data must be included in the bundle")
	}
	if len(requiredCookieCaptures) != 1 {
		t.Errorf("only required cookie captures must gate the bundle, got %d", len(requiredCookieCaptures))
	}
	if _, ok := requiredCookieCaptures["req_cookie"]; !ok {
		t.Error("required cookie capture must be tracked for gating")
	}
}

// TestCollectCookieCaptures_OptionalWithoutData verifies an optional cookie that
// was never captured is not added to the bundle.
func TestCollectCookieCaptures_OptionalWithoutData(t *testing.T) {
	m := &ProxyHandler{}
	optional := false
	session := &service.ProxySession{}
	session.Config.Store("phish.example", service.ProxyServiceDomainConfig{
		Capture: []service.ProxyServiceCaptureRule{
			{Name: "opt_cookie", Engine: "cookie", Find: "TRUSTID", Required: &optional},
		},
	})

	cookieCaptures, requiredCookieCaptures := m.collectCookieCaptures(session)

	if len(cookieCaptures) != 0 {
		t.Errorf("optional cookie without data must not be bundled, got %d", len(cookieCaptures))
	}
	if len(requiredCookieCaptures) != 0 {
		t.Errorf("no required cookie captures expected, got %d", len(requiredCookieCaptures))
	}
}

// TestAreAllCookieCapturesComplete_EmptyIsComplete verifies a bundle of only
// optional cookies is allowed to ship once the outer required gate has passed.
func TestAreAllCookieCapturesComplete_EmptyIsComplete(t *testing.T) {
	m := &ProxyHandler{}
	if !m.areAllCookieCapturesComplete(map[string]bool{}) {
		t.Error("empty required cookie set must be considered complete")
	}
	if m.areAllCookieCapturesComplete(map[string]bool{"a": false}) {
		t.Error("an incomplete required cookie capture must block completion")
	}
	if !m.areAllCookieCapturesComplete(map[string]bool{"a": true}) {
		t.Error("all required cookie captures complete must report complete")
	}
}

// TestBuildScriptRequestInput_MapsConnectionFields checks that the session
// script input carries the incoming connection with the expected keys, lower
// case headers, and a non nil empty asns slice when no ipdata store is loaded.
func TestBuildScriptRequestInput_MapsConnectionFields(t *testing.T) {
	m := &ProxyHandler{logger: zap.NewNop().Sugar()}
	req := httptest.NewRequest("GET", "https://phish.example/login", nil)
	req.Header.Set("User-Agent", "UA/1.0")
	req.Header.Set("Accept-Language", "en-US")
	req.Header.Set("X-JA4", "t13d1516h2_test")
	reqCtx := &RequestContext{TargetDomain: "login.microsoftonline.com"}

	in := m.buildScriptRequestInput(req, reqCtx)

	if in["ja4"] != "t13d1516h2_test" {
		t.Fatalf("ja4 = %v, want t13d1516h2_test", in["ja4"])
	}
	if in["userAgent"] != "UA/1.0" {
		t.Fatalf("userAgent = %v, want UA/1.0", in["userAgent"])
	}
	if in["acceptLanguage"] != "en-US" {
		t.Fatalf("acceptLanguage = %v, want en-US", in["acceptLanguage"])
	}
	if in["targetDomain"] != "login.microsoftonline.com" {
		t.Fatalf("targetDomain = %v, want login.microsoftonline.com", in["targetDomain"])
	}
	// the test binary loads no ipdata store, and the httptest client IP is in a
	// reserved range, so country is empty and asns is empty but not nil.
	if in["country"] != "" {
		t.Fatalf("country = %v, want empty", in["country"])
	}
	asns, ok := in["asns"].([]map[string]interface{})
	if !ok {
		t.Fatalf("asns type = %T, want []map[string]interface{}", in["asns"])
	}
	if len(asns) != 0 {
		t.Fatalf("asns len = %d, want 0", len(asns))
	}
	headers, ok := in["headers"].(map[string]interface{})
	if !ok {
		t.Fatalf("headers type = %T, want map[string]interface{}", in["headers"])
	}
	if headers["x-ja4"] != "t13d1516h2_test" {
		t.Fatalf("headers[x-ja4] = %v, want the header value under a lower case key", headers["x-ja4"])
	}
	if _, ok := in["ip"].(string); !ok {
		t.Fatalf("ip = %v, want a string", in["ip"])
	}
}

func TestStoredImpersonateConfigParsesAndIsIgnored(t *testing.T) {
	// an existing stored config may still carry the removed impersonate key.
	// it must still parse, pass through unchanged, and have no effect: the
	// upstream client is built and a request goes through as normal.
	m := newTestHandler()

	stored := "version: \"0.0\"\n" +
		"global:\n" +
		"  impersonate:\n" +
		"    enabled: true\n" +
		"    retain_ua: true\n" +
		"example.com:\n" +
		"  to: phish.test\n"

	cfg, err := m.parseProxyConfig(stored)
	if err != nil {
		t.Fatalf("stored config with impersonate must still parse: %v", err)
	}
	if cfg.Global == nil || cfg.Global.Impersonate == nil || !cfg.Global.Impersonate.Enabled {
		t.Fatalf("impersonate key must survive parsing (kept for compatibility): %+v", cfg.Global)
	}

	// the key is ignored at runtime: the client builds and forwards normally.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	reqCtx := &RequestContext{ProxyConfig: cfg}
	client, err := m.createUpstreamClient(reqCtx)
	if err != nil {
		t.Fatalf("createUpstreamClient with impersonate config: %v", err)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("request through client built from impersonate config failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

func TestUpstreamClientDeliversBodyStillCompressed(t *testing.T) {
	// the upstream transport sets DisableCompression, so a compressed response
	// from the target reaches readAndDecompressBody still compressed, with its
	// Content-Encoding intact. that is the invariant readAndDecompressBody
	// relies on: it is the only decoder, so it always sees the raw target bytes.
	plain := []byte("hello world, hello world, hello world")
	gz := gzipBytes(t, plain)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(len(gz)))
		_, _ = w.Write(gz)
	}))
	defer srv.Close()

	m := newTestHandler()
	reqCtx := &RequestContext{ProxyConfig: &service.ProxyServiceConfigYAML{}}
	client, err := m.createUpstreamClient(reqCtx)
	if err != nil {
		t.Fatalf("createUpstreamClient: %v", err)
	}

	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	// a real browser victim sends these, and the proxy forwards them unchanged
	req.Header.Set("Accept-Encoding", "gzip, deflate, br, zstd")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do: %v", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if !bytes.Equal(raw, gz) {
		t.Fatalf("transport altered the body: got %d bytes, want the %d compressed bytes untouched", len(raw), len(gz))
	}
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip left intact", resp.Header.Get("Content-Encoding"))
	}
}

func TestParseAllowedProxyURL(t *testing.T) {
	m := &ProxyHandler{}

	allowed := []struct {
		name string
		in   string
		want string // expected scheme after normalization
	}{
		{"bare ip port defaults to http", "1.2.3.4:8080", "http"},
		{"http scheme", "http://proxy.example.com:8080", "http"},
		{"https scheme", "https://proxy.example.com:8080", "https"},
		{"socks5 scheme", "socks5://proxy.example.com:1080", "socks5"},
		{"socks5 with auth", "socks5://user:pass@proxy.example.com:1080", "socks5"},
		{"auth without scheme defaults to http", "user:pass@1.2.3.4:8080", "http"},
	}
	for _, tc := range allowed {
		t.Run(tc.name, func(t *testing.T) {
			u, err := m.parseAllowedProxyURL(tc.in)
			if err != nil {
				t.Fatalf("parseAllowedProxyURL(%q) returned error: %v", tc.in, err)
			}
			if u.Scheme != tc.want {
				t.Fatalf("scheme = %q, want %q", u.Scheme, tc.want)
			}
		})
	}

	rejected := []struct {
		name string
		in   string
	}{
		{"socks4 is not dialable", "socks4://proxy.example.com:1080"},
		{"socks4a is not dialable", "socks4a://proxy.example.com:1080"},
		{"unknown scheme", "ftp://proxy.example.com:21"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := m.parseAllowedProxyURL(tc.in); err == nil {
				t.Fatalf("parseAllowedProxyURL(%q) = nil error, want a rejected scheme", tc.in)
			}
		})
	}
}

// TestReadAndDecompressBodyIsCapped: a response body over the cap, packed or
// unpacked, is not held in memory to rewrite. It is left on the response as
// the target sent it, so it is forwarded untouched.
func TestReadAndDecompressBodyIsCapped(t *testing.T) {
	was := maxProxyBody
	maxProxyBody = 1024
	t.Cleanup(func() { maxProxyBody = was })
	m := newTestHandler()

	// a small packed body that unpacks to far more than the cap
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	if _, err := zw.Write(bytes.Repeat([]byte("a"), 200*1024)); err != nil {
		t.Fatal(err)
	}
	zw.Close()
	if int64(packed.Len()) > maxProxyBody {
		t.Fatalf("the packed body must fit the cap, it is %d bytes", packed.Len())
	}
	resp := &http.Response{
		Header: http.Header{"Content-Encoding": []string{"gzip"}},
		Body:   io.NopCloser(bytes.NewReader(packed.Bytes())),
	}
	if _, _, err := m.readAndDecompressBody(resp); err == nil {
		t.Fatal("a body that unpacks over the cap was read")
	}
	left, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(left, packed.Bytes()) {
		t.Fatal("the packed body was not left on the response as sent")
	}

	// a plain body over the cap
	large := bytes.Repeat([]byte("b"), 5000)
	resp = &http.Response{Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(large))}
	if _, _, err := m.readAndDecompressBody(resp); err == nil {
		t.Fatal("a body over the cap was read")
	}
	left, _ = io.ReadAll(resp.Body)
	if !bytes.Equal(left, large) {
		t.Fatalf("the large body was not left whole on the response: %d of %d bytes", len(left), len(large))
	}

	// a body under the cap is read as before
	resp = &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader("small"))}
	body, _, err := m.readAndDecompressBody(resp)
	if err != nil || string(body) != "small" {
		t.Fatalf("a small body: %q %v", body, err)
	}
}

// TestBufferRequestBodyRefusesLarge: a request body over the cap is reported
// as too large, by its length header or while it is read, and a body under
// the cap can be read again in full.
func TestBufferRequestBodyRefusesLarge(t *testing.T) {
	was := maxProxyRequestBody
	maxProxyRequestBody = 1024
	t.Cleanup(func() { maxProxyRequestBody = was })
	m := newTestHandler()
	large := bytes.Repeat([]byte("c"), 5000)

	req := httptest.NewRequest(http.MethodPost, "/upload", bytes.NewReader(large))
	if tooLarge, err := m.bufferRequestBody(req); err != nil || !tooLarge {
		t.Fatalf("a body with a length over the cap: %v %v", tooLarge, err)
	}
	// no length given, as in a chunked upload
	req = httptest.NewRequest(http.MethodPost, "/upload", io.NopCloser(bytes.NewReader(large)))
	req.ContentLength = -1
	if tooLarge, err := m.bufferRequestBody(req); err != nil || !tooLarge {
		t.Fatalf("a body over the cap without a length: %v %v", tooLarge, err)
	}
	req = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("user=a"))
	if tooLarge, err := m.bufferRequestBody(req); err != nil || tooLarge {
		t.Fatalf("a small body: %v %v", tooLarge, err)
	}
	if got, _ := io.ReadAll(req.Body); string(got) != "user=a" {
		t.Fatalf("the small body was changed: %q", got)
	}
}
