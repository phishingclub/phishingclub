package service

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/sso"
	"gorm.io/gorm"
)

const (
	testOIDCClient = "portal-client"
	testOIDCSecret = "portal-secret"
)

// testOIDCCode is what the provider hands out for one code
type testOIDCCode struct {
	claims      map[string]any
	challenge   string
	redirectURI string
	badSig      bool
}

// testOIDC is an OpenID Connect provider for the tests: discovery, JWKS and
// a token endpoint that checks the client, the redirect URI and PKCE and
// returns an RS256 ID token of the claims registered for the code
type testOIDC struct {
	t      *testing.T
	srv    *httptest.Server
	key    *rsa.PrivateKey
	other  *rsa.PrivateKey
	mu     sync.Mutex
	codes  map[string]*testOIDCCode
	tokens int
	// onToken runs before the token endpoint answers
	onToken func()
}

func newTestOIDC(t *testing.T) *testOIDC {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &testOIDC{t: t, key: key, other: other, codes: map[string]*testOIDCCode{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                p.srv.URL,
			"authorization_endpoint":                p.srv.URL + "/authorize",
			"token_endpoint":                        p.srv.URL + "/token",
			"jwks_uri":                              p.srv.URL + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
			{Key: &p.key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"},
		}})
	})
	mux.HandleFunc("/token", p.token)
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func (p *testOIDC) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id != testOIDCClient || secret != testOIDCSecret {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client"})
		return
	}
	p.mu.Lock()
	c := p.codes[r.PostForm.Get("code")]
	delete(p.codes, r.PostForm.Get("code"))
	p.tokens++
	onToken := p.onToken
	p.mu.Unlock()
	if onToken != nil {
		onToken()
	}
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if c == nil || c.redirectURI != r.PostForm.Get("redirect_uri") ||
		base64.RawURLEncoding.EncodeToString(sum[:]) != c.challenge {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
		return
	}
	key := p.key
	if c.badSig {
		key = p.other
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key},
		(&jose.SignerOptions{}).WithHeader("kid", "k1").WithType("JWT"))
	if err != nil {
		p.t.Error(err)
		return
	}
	payload, _ := json.Marshal(c.claims)
	jws, err := signer.Sign(payload)
	if err != nil {
		p.t.Error(err)
		return
	}
	idToken, _ := jws.CompactSerialize()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "at", "token_type": "Bearer", "expires_in": 300, "id_token": idToken,
	})
}

// portalSSOFixture is the portal auth fixture with portal SSO and a test
// provider
type portalSSOFixture struct {
	*portalAuthFixture
	sso      *PortalSSO
	provider *testOIDC
	ssoRepo  *repository.CompanyPortalSSO
}

func newPortalSSOFixture(t *testing.T) *portalSSOFixture {
	t.Helper()
	base := newPortalAuthFixture(t)
	if err := base.db.AutoMigrate(&database.CompanyPortalSSO{}, &database.CompanyPortalSSODomain{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := &repository.CompanyPortalSSO{DB: base.db}
	base.auth.SSORepository = repo
	f := &portalSSOFixture{portalAuthFixture: base, provider: newTestOIDC(t), ssoRepo: repo}
	f.sso = &PortalSSO{
		Common:            base.policy.Common,
		SSORepository:     repo,
		UserRepository:    base.users,
		CompanyRepository: base.auth.CompanyRepository,
		DomainRepository:  base.auth.DomainRepository,
		SessionRepository: base.sessions,
		PolicyService:     base.policy,
		Auth:              base.auth,
	}
	return f
}

// oidcConfig is an enabled generic config of the test provider
func (f *portalSSOFixture) oidcConfig() *model.CompanyPortalSSO {
	return &model.CompanyPortalSSO{
		Enabled:      true,
		Preset:       model.PortalSSOPresetOIDC,
		IssuerURL:    f.provider.srv.URL,
		ClientID:     testOIDCClient,
		ClientSecret: testOIDCSecret,
	}
}

func (f *portalSSOFixture) save(companyID uuid.UUID, cfg *model.CompanyPortalSSO) *model.CompanyPortalSSOView {
	f.t.Helper()
	v, err := f.sso.Upsert(f.ctx, f.session, &companyID, cfg)
	if err != nil {
		f.t.Fatalf("save sso: %v", err)
	}
	return v
}

// flow is one SSO login up to the callback. company is the last part of
// the redirect URI path, the company the callback route gets.
type flow struct {
	authURL *url.URL
	cookie  string
	state   string
	nonce   string
	company string
}

func newFlow(t *testing.T, u *url.URL, cookie string) *flow {
	t.Helper()
	q := u.Query()
	cb, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		t.Fatal(err)
	}
	company, found := strings.CutPrefix(cb.Path, model.PortalSSOCallbackPath+"/")
	if !found {
		t.Fatalf("redirect uri %q is not a company callback", cb)
	}
	return &flow{authURL: u, cookie: cookie, state: q.Get("state"), nonce: q.Get("nonce"), company: company}
}

// start runs the login start on the host
func (f *portalSSOFixture) start(host PortalHost) *flow {
	f.t.Helper()
	raw, cookie, err := f.sso.StartLogin(f.ctx, host, "")
	if err != nil {
		f.t.Fatalf("start: %v", err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	return newFlow(f.t, u, cookie)
}

// code registers a code for the flow with the default claims of the user,
// changed by edit
func (f *portalSSOFixture) code(fl *flow, sub, email string, edit func(c map[string]any)) string {
	f.t.Helper()
	q := fl.authURL.Query()
	claims := map[string]any{
		"iss":            f.provider.srv.URL,
		"aud":            testOIDCClient,
		"sub":            sub,
		"email":          email,
		"email_verified": true,
		"nonce":          fl.nonce,
		"iat":            time.Now().Unix(),
		"exp":            time.Now().Add(5 * time.Minute).Unix(),
	}
	c := &testOIDCCode{claims: claims, challenge: q.Get("code_challenge"), redirectURI: q.Get("redirect_uri")}
	if edit != nil {
		edit(claims)
	}
	if v, ok := claims["badSig"]; ok {
		delete(claims, "badSig")
		c.badSig = v == true
	}
	code := uuid.NewString()
	f.provider.mu.Lock()
	f.provider.codes[code] = c
	f.provider.mu.Unlock()
	return code
}

// login runs a whole SSO login on the host for the claims
func (f *portalSSOFixture) login(host PortalHost, sub, email string, edit func(c map[string]any)) (string, string, error) {
	f.t.Helper()
	fl := f.start(host)
	code := f.code(fl, sub, email, edit)
	return f.sso.Callback(f.ctx, client(host), PortalSSOCallback{CompanyID: fl.company, Cookie: fl.cookie, State: fl.state, Code: code})
}

func wantReason(t *testing.T, err error, reason string) {
	t.Helper()
	var e *PortalSSOError
	if !errors.As(err, &e) {
		t.Fatalf("want SSO refusal %q, got %v", reason, err)
	}
	if e.Reason != reason {
		t.Fatalf("want reason %q, got %q (%s)", reason, e.Reason, e.Detail)
	}
}

func (f *portalSSOFixture) ssoID(id uuid.UUID) string {
	f.t.Helper()
	return f.storedUser(id).SSOID
}

func (f *portalSSOFixture) setEmail(id uuid.UUID, email string) {
	f.t.Helper()
	if err := f.db.Model(&database.User{}).Where("id = ?", id.String()).Update("email", email).Error; err != nil {
		f.t.Fatal(err)
	}
}

// TestPortalSSOFirstLinkAndSubject checks the first login links by verified
// email inside the company, later logins match the subject even after the
// email changed, and the session is a full SSO session of the host
func TestPortalSSOFirstLinkAndSubject(t *testing.T) {
	f := newPortalSSOFixture(t)
	f.save(f.c1, f.oidcConfig())
	alice := f.user("alice", data.RoleCompanyUser, &f.c1, false)
	f.setEmail(alice, "Alice@Example.test")

	// the redirect URL is the callback of the host, never anything else
	fl := f.start(f.host1)
	if got := fl.authURL.Query().Get("redirect_uri"); got != "https://portal.c1.test/api/portal/v1/sso/callback/"+f.c1.String() {
		t.Fatalf("redirect uri %q", got)
	}
	if fl.authURL.Query().Get("code_challenge_method") != "S256" || fl.nonce == "" || fl.state == "" {
		t.Fatalf("auth url misses PKCE, nonce or state: %s", fl.authURL)
	}
	code := f.code(fl, "sub-alice", "alice@example.test", nil)
	token, next, err := f.sso.Callback(f.ctx, client(f.host1), PortalSSOCallback{CompanyID: fl.company, Cookie: fl.cookie, State: fl.state, Code: code})
	if err != nil || next != model.PortalLoginDone {
		t.Fatalf("first login: next %q err %v", next, err)
	}
	if f.ssoID(alice) != "sub-alice" {
		t.Fatalf("sub not linked: %q", f.ssoID(alice))
	}
	ps, err := f.auth.Authenticate(f.ctx, token, client(f.host1))
	if err != nil || ps.AuthMethod != model.PortalAuthSSO {
		t.Fatalf("session: %v %+v", err, ps)
	}
	if _, err := f.auth.Authenticate(f.ctx, token, client(f.host2)); err == nil {
		t.Fatal("session accepted on another host")
	}
	if !strings.Contains(f.audit.String(), "PortalAuth.SSOLink") {
		t.Fatal("first link not audited")
	}

	// the provider changes the email, the subject still matches, even
	// unverified
	_, next, err = f.login(f.host1, "sub-alice", "renamed@example.test", func(c map[string]any) {
		c["email_verified"] = false
	})
	if err != nil || next != model.PortalLoginDone {
		t.Fatalf("login by subject: %q %v", next, err)
	}
	// a new subject with the old email does not take the linked account
	_, _, err = f.login(f.host1, "sub-other", "alice@example.test", nil)
	wantReason(t, err, PortalSSOReasonNoAccount)
	for _, secret := range []string{testOIDCSecret, "sub-alice\"", "\"code\""} {
		if strings.Contains(f.audit.String(), secret) {
			t.Fatalf("audit log holds %q", secret)
		}
	}
}

// TestPortalSSOMatchingScope checks the email rules and that no user outside
// the company of the host, and no user of another role, ever matches
func TestPortalSSOMatchingScope(t *testing.T) {
	f := newPortalSSOFixture(t)
	f.save(f.c1, f.oidcConfig())
	f.save(f.c2, f.oidcConfig())
	bob := f.user("bob", data.RoleCompanyUser, &f.c2, false)
	admin := f.user("root", data.RoleSuperAdministrator, nil, false)
	if err := f.users.SetSSOID(f.ctx, &admin, "sub-root"); err != nil {
		t.Fatal(err)
	}
	carol := f.user("carol", data.RoleCompanyUser, &f.c1, false)

	// bob of c2 on the c1 host: by email and by his subject
	_, _, err := f.login(f.host1, "sub-bob", "bob@example.test", nil)
	wantReason(t, err, PortalSSOReasonNoAccount)
	if _, _, err := f.login(f.host2, "sub-bob", "bob@example.test", nil); err != nil {
		t.Fatalf("bob on his host: %v", err)
	}
	_, _, err = f.login(f.host1, "sub-bob", "nobody@example.test", nil)
	wantReason(t, err, PortalSSOReasonNoAccount)
	if f.ssoID(bob) != "sub-bob" {
		t.Fatal("bob link changed")
	}
	// an administrator with the subject or the email never matches
	_, _, err = f.login(f.host1, "sub-root", "root@example.test", nil)
	wantReason(t, err, PortalSSOReasonNoAccount)

	// email rules for the first link
	_, _, err = f.login(f.host1, "sub-carol", "carol@example.test", func(c map[string]any) { c["email_verified"] = false })
	wantReason(t, err, PortalSSOReasonEmailNotVerified)
	_, _, err = f.login(f.host1, "sub-carol", "carol@example.test", func(c map[string]any) { delete(c, "email_verified") })
	wantReason(t, err, PortalSSOReasonEmailNotVerified)
	_, _, err = f.login(f.host1, "sub-carol", "", nil)
	wantReason(t, err, PortalSSOReasonNoEmail)
	if f.ssoID(carol) != "" {
		t.Fatal("carol linked without a verified email")
	}
	// a locked user is refused like a missing one
	until := time.Now().Add(time.Hour)
	if err := f.db.Model(&database.User{}).Where("id = ?", carol.String()).Update("locked_until", until).Error; err != nil {
		t.Fatal(err)
	}
	_, _, err = f.login(f.host1, "sub-carol", "carol@example.test", nil)
	wantReason(t, err, PortalSSOReasonNoAccount)
}

// TestPortalSSOTokenChecks checks the callback refuses a bad state, a
// missing or old cookie, a cookie of another host and every ID token the
// verifier must refuse
func TestPortalSSOTokenChecks(t *testing.T) {
	f := newPortalSSOFixture(t)
	cfg := f.oidcConfig()
	cfg.ACRValues = "urn:mfa"
	f.save(f.c1, cfg)
	f.save(f.c2, f.oidcConfig())
	dave := f.user("dave", data.RoleCompanyUser, &f.c1, false)
	ok := func(c map[string]any) { c["acr"] = "urn:mfa" }

	cases := []struct {
		name   string
		edit   func(c map[string]any)
		reason string
	}{
		{"nonce", func(c map[string]any) { ok(c); c["nonce"] = "other" }, PortalSSOReasonFailed},
		{"no nonce", func(c map[string]any) { ok(c); delete(c, "nonce") }, PortalSSOReasonFailed},
		{"issuer", func(c map[string]any) { ok(c); c["iss"] = f.provider.srv.URL + "/other" }, PortalSSOReasonFailed},
		{"audience", func(c map[string]any) { ok(c); c["aud"] = "other-client" }, PortalSSOReasonFailed},
		{"expired", func(c map[string]any) { ok(c); c["exp"] = time.Now().Add(-time.Hour).Unix() }, PortalSSOReasonFailed},
		{"signature", func(c map[string]any) { ok(c); c["badSig"] = true }, PortalSSOReasonFailed},
		{"acr", func(c map[string]any) { c["acr"] = "urn:weak" }, PortalSSOReasonMFARequired},
		{"no acr", nil, PortalSSOReasonMFARequired},
	}
	for _, tc := range cases {
		_, _, err := f.login(f.host1, "sub-dave", "dave@example.test", tc.edit)
		if err == nil {
			t.Fatalf("%s: accepted", tc.name)
		}
		wantReason(t, err, tc.reason)
	}
	if f.ssoID(dave) != "" {
		t.Fatal("refused tokens linked the user")
	}

	// state and cookie
	fl := f.start(f.host1)
	code := f.code(fl, "sub-dave", "dave@example.test", ok)
	_, _, err := f.sso.Callback(f.ctx, client(f.host1), PortalSSOCallback{CompanyID: fl.company, Cookie: fl.cookie, State: "wrong", Code: code})
	wantReason(t, err, PortalSSOReasonFailed)
	_, _, err = f.sso.Callback(f.ctx, client(f.host1), PortalSSOCallback{CompanyID: fl.company, Cookie: fl.cookie, State: "", Code: code})
	wantReason(t, err, PortalSSOReasonFailed)
	_, _, err = f.sso.Callback(f.ctx, client(f.host1), PortalSSOCallback{CompanyID: fl.company, State: fl.state, Code: code})
	wantReason(t, err, PortalSSOReasonExpired)
	_, _, err = f.sso.Callback(f.ctx, client(f.host1), PortalSSOCallback{CompanyID: fl.company, Cookie: "garbage", State: fl.state, Code: code})
	wantReason(t, err, PortalSSOReasonExpired)
	// the cookie made on c1 on the host of c2
	_, _, err = f.sso.Callback(f.ctx, client(f.host2), PortalSSOCallback{CompanyID: fl.company, Cookie: fl.cookie, State: fl.state, Code: code})
	wantReason(t, err, PortalSSOReasonFailed)
	// an old cookie
	st, _ := decodeSSOState(fl.cookie)
	st.Issued = time.Now().Add(-PortalSSOCookieLife - time.Second).Unix()
	old, _ := encodeSSOState(st)
	_, _, err = f.sso.Callback(f.ctx, client(f.host1), PortalSSOCallback{CompanyID: fl.company, Cookie: old, State: fl.state, Code: code})
	wantReason(t, err, PortalSSOReasonExpired)
	// the provider refused
	_, _, err = f.sso.Callback(f.ctx, client(f.host1), PortalSSOCallback{CompanyID: fl.company, Cookie: fl.cookie, State: fl.state, ProviderError: "access_denied"})
	wantReason(t, err, PortalSSOReasonFailed)
	// none of the refusals reached the token endpoint
	if f.provider.tokens != len(cases) {
		t.Fatalf("token endpoint called %d times", f.provider.tokens)
	}
	// the same flow still works with the right state
	if _, _, err := f.sso.Callback(f.ctx, client(f.host1), PortalSSOCallback{CompanyID: fl.company, Cookie: fl.cookie, State: fl.state, Code: code}); err != nil {
		t.Fatalf("good callback: %v", err)
	}
}

// TestPortalSSOEntra checks the entra preset: one tenant only, the issuer
// built from it, and the first link needs xms_edov, not email_verified
func TestPortalSSOEntra(t *testing.T) {
	f := newPortalSSOFixture(t)
	for _, tenant := range []string{"common", "organizations", "consumers", "Common", "not-a-guid", ""} {
		_, err := f.sso.Upsert(f.ctx, f.session, &f.c1, &model.CompanyPortalSSO{
			Enabled: true, Preset: model.PortalSSOPresetEntra, TenantID: tenant, ClientID: testOIDCClient,
		})
		if err == nil {
			t.Fatalf("tenant %q accepted", tenant)
		}
	}
	// discovery of the real issuer is not reachable here, the test client
	// stands in for it
	var built []string
	f.sso.buildClient = func(ctx context.Context, cfg *model.CompanyPortalSSO) (*sso.OIDCClient, error) {
		built = append(built, cfg.IssuerURL)
		test := *cfg
		test.IssuerURL = f.provider.srv.URL
		return (&PortalSSO{}).newClient(ctx, &test)
	}
	tenant := "7f0c2e35-5d55-4b8e-9b0a-2f4a3b6c1d2e"
	v := f.save(f.c1, &model.CompanyPortalSSO{
		Enabled: true, Preset: model.PortalSSOPresetEntra, TenantID: strings.ToUpper(tenant), ClientID: testOIDCClient,
		ClientSecret: testOIDCSecret, IssuerURL: "https://evil.test",
	})
	want := "https://login.microsoftonline.com/" + tenant + "/v2.0"
	if v.SSO.IssuerURL != want || built[0] != want {
		t.Fatalf("issuer %q built %v", v.SSO.IssuerURL, built)
	}
	erin := f.user("erin", data.RoleCompanyUser, &f.c1, false)
	_, _, err := f.login(f.host1, "sub-erin", "erin@example.test", nil)
	wantReason(t, err, PortalSSOReasonEmailNotVerified)
	_, _, err = f.login(f.host1, "sub-erin", "erin@example.test", func(c map[string]any) { c["xms_edov"] = false })
	wantReason(t, err, PortalSSOReasonEmailNotVerified)
	if _, _, err := f.login(f.host1, "sub-erin", "erin@example.test", func(c map[string]any) {
		c["email_verified"] = false
		c["xms_edov"] = true
	}); err != nil {
		t.Fatalf("edov login: %v", err)
	}
	if f.ssoID(erin) != "sub-erin" {
		t.Fatal("not linked")
	}
}

// TestPortalSSOConfigRules checks the admin side: auth, secret never
// returned and kept when blank, SSO only needs SSO on, a broken provider is
// not saved as enabled, the label rules, and the session and link effects
// of a change
func TestPortalSSOConfigRules(t *testing.T) {
	f := newPortalSSOFixture(t)
	user := sessionWithRole(data.RoleCompanyUser)
	if _, err := f.sso.Get(f.ctx, user, &f.c1); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("company admin session allowed: %v", err)
	}
	if _, err := f.sso.Upsert(f.ctx, user, &f.c1, f.oidcConfig()); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("company admin save allowed: %v", err)
	}
	v := f.save(f.c1, f.oidcConfig())
	if v.CallbackURL != "https://portal.c1.test/api/portal/v1/sso/callback/"+f.c1.String() || !v.SSO.HasClientSecret {
		t.Fatalf("view %+v", v)
	}
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), testOIDCSecret) {
		t.Fatal("secret in the answer")
	}
	// blank keeps the secret: the login still works
	cfg := f.oidcConfig()
	cfg.ClientSecret = ""
	cfg.ButtonLabel = "Sign in with Contoso"
	f.save(f.c1, cfg)
	stored, _ := f.ssoRepo.GetByCompanyID(f.ctx, f.c1)
	if stored.ClientSecret != testOIDCSecret || stored.ButtonLabel != "Sign in with Contoso" {
		t.Fatalf("stored %+v", stored)
	}
	for name, bad := range map[string]*model.CompanyPortalSSO{
		"sso only off":  {Preset: "oidc", IssuerURL: f.provider.srv.URL, ClientID: "x", SSOOnly: true},
		"label long":    {Preset: "oidc", ButtonLabel: strings.Repeat("a", 41)},
		"label markup":  {Preset: "oidc", ButtonLabel: "<b>x</b>"},
		"preset":        {Preset: "saml"},
		"no openid":     {Preset: "oidc", Scopes: "email"},
		"issuer scheme": {Preset: "oidc", IssuerURL: "file:///etc"},
		"no client":     {Enabled: true, Preset: "oidc", IssuerURL: f.provider.srv.URL},
		"unreachable":   {Enabled: true, Preset: "oidc", IssuerURL: "http://127.0.0.1:1", ClientID: "x"},
	} {
		if _, err := f.sso.Upsert(f.ctx, f.session, &f.c2, bad); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if row, _ := f.sso.getOrNil(f.ctx, f.c2); row != nil {
		t.Fatal("a refused config was saved")
	}
	info, _ := f.sso.LoginInfo(f.ctx, f.c1)
	if !info.Enabled || info.Label != "Sign in with Contoso" || info.SSOOnly {
		t.Fatalf("login info %+v", info)
	}
	if res, err := f.sso.Test(f.ctx, f.session, &f.c1); err != nil || !res.OK {
		t.Fatalf("test %+v %v", res, err)
	}
}

// TestPortalSSOChangesEndSessions checks SSO only blocks password login and
// ends password sessions, turning SSO off ends SSO sessions and refuses SSO,
// and a new issuer or client clears every link and ends the sessions of
// the linked users
func TestPortalSSOChangesEndSessions(t *testing.T) {
	f := newPortalSSOFixture(t)
	f.save(f.c1, f.oidcConfig())
	frank := f.user("frank", data.RoleCompanyUser, &f.c1, true)
	gina := f.user("gina", data.RoleCompanyUser, &f.c1, true)
	other := f.user("hank", data.RoleCompanyUser, &f.c2, true)

	pw := f.signIn("gina", f.host1, 0)
	otherPW := f.signIn("hank", f.host2, 0)
	ssoToken, _, err := f.login(f.host1, "sub-frank", "frank@example.test", nil)
	if err != nil {
		t.Fatal(err)
	}

	// SSO only: password login refused like wrong credentials, password
	// sessions of the company end, SSO sessions stay
	cfg := f.oidcConfig()
	cfg.SSOOnly = true
	f.save(f.c1, cfg)
	if _, _, err := f.auth.Login(f.ctx, client(f.host1), "gina", testPortalPassword, ""); !errors.Is(err, ErrPortalInvalidCredentials) {
		t.Fatalf("password login under SSO only: %v", err)
	}
	if _, err := f.auth.Authenticate(f.ctx, pw, client(f.host1)); err == nil {
		t.Fatal("password session kept under SSO only")
	}
	if _, err := f.auth.Authenticate(f.ctx, ssoToken, client(f.host1)); err != nil {
		t.Fatalf("SSO session ended: %v", err)
	}
	if _, err := f.auth.Authenticate(f.ctx, otherPW, client(f.host2)); err != nil {
		t.Fatalf("session of another company ended: %v", err)
	}
	if info, _ := f.sso.LoginInfo(f.ctx, f.c1); !info.SSOOnly {
		t.Fatal("login info misses SSO only")
	}

	// a new client clears the links and ends the SSO sessions
	cfg.ClientID = "other-client"
	cfg.SSOOnly = false
	f.save(f.c1, cfg)
	if f.ssoID(frank) != "" {
		t.Fatal("link kept after the client changed")
	}
	if _, err := f.auth.Authenticate(f.ctx, ssoToken, client(f.host1)); err == nil {
		t.Fatal("SSO session kept after the client changed")
	}
	f.save(f.c1, f.oidcConfig())

	// turning SSO off ends SSO sessions and refuses SSO
	ssoToken, _, err = f.login(f.host1, "sub-frank", "frank@example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	pw = f.signIn("gina", f.host1, 1)
	off := f.oidcConfig()
	off.Enabled = false
	f.save(f.c1, off)
	if _, err := f.auth.Authenticate(f.ctx, ssoToken, client(f.host1)); err == nil {
		t.Fatal("SSO session kept after SSO was turned off")
	}
	if _, err := f.auth.Authenticate(f.ctx, pw, client(f.host1)); err != nil {
		t.Fatalf("password session ended: %v", err)
	}
	if _, _, err := f.sso.StartLogin(f.ctx, f.host1, ""); PortalSSOReason(err) != PortalSSOReasonDisabled {
		t.Fatalf("start with SSO off: %v", err)
	}
	// an issuer change clears the links too
	f.save(f.c1, f.oidcConfig())
	if _, _, err := f.login(f.host1, "sub-frank", "frank@example.test", nil); err != nil {
		t.Fatal(err)
	}
	moved := f.oidcConfig()
	moved.IssuerURL = newTestOIDC(t).srv.URL
	f.save(f.c1, moved)
	if f.ssoID(frank) != "" || f.sessionCount(frank) != 0 {
		t.Fatal("link or session kept after the issuer changed")
	}
	// delete clears what is left
	f.save(f.c1, f.oidcConfig())
	if _, _, err := f.login(f.host1, "sub-frank", "frank@example.test", nil); err != nil {
		t.Fatal(err)
	}
	if err := f.sso.Delete(f.ctx, f.session, &f.c1); err != nil {
		t.Fatal(err)
	}
	if f.ssoID(frank) != "" || f.sessionCount(frank) != 0 {
		t.Fatal("delete kept the link or the sessions")
	}
	if f.sessionCount(gina) == 0 || f.sessionCount(other) == 0 {
		t.Fatal("delete ended password sessions")
	}
	f.sso.mu.Lock()
	_, cached := f.sso.clients[f.c1]
	f.sso.mu.Unlock()
	if cached {
		t.Fatal("client kept after delete")
	}
}

// TestPortalSSORequireTOTP checks TOTP after SSO gives the TOTP step for an
// enrolled user and the setup step otherwise, and the session stays SSO
func TestPortalSSORequireTOTP(t *testing.T) {
	f := newPortalSSOFixture(t)
	cfg := f.oidcConfig()
	cfg.SSORequireTOTP = true
	f.save(f.c1, cfg)
	f.user("ivan", data.RoleCompanyUser, &f.c1, true)
	f.user("jane", data.RoleCompanyUser, &f.c1, false)

	token, next, err := f.login(f.host1, "sub-ivan", "ivan@example.test", nil)
	if err != nil || next != model.PortalStageTOTP {
		t.Fatalf("enrolled: %q %v", next, err)
	}
	if _, err := f.auth.Authenticate(f.ctx, token, client(f.host1)); err == nil {
		t.Fatal("TOTP step accepted as a full session")
	}
	full, next, err := f.auth.LoginTOTP(f.ctx, client(f.host1), token, codeAt(t, testPortalSecret, 0))
	if err != nil || next != model.PortalLoginDone {
		t.Fatalf("totp: %q %v", next, err)
	}
	ps, err := f.auth.Authenticate(f.ctx, full, client(f.host1))
	if err != nil || ps.AuthMethod != model.PortalAuthSSO {
		t.Fatalf("full: %v", err)
	}
	if _, next, err := f.login(f.host1, "sub-jane", "jane@example.test", nil); err != nil || next != model.PortalStageTOTPSetup {
		t.Fatalf("not enrolled: %q %v", next, err)
	}

	// turning TOTP after SSO on ends the SSO sessions made without it, not
	// the password sessions
	off := f.oidcConfig()
	f.save(f.c1, off)
	plain, next, err := f.login(f.host1, "sub-ivan", "ivan@example.test", nil)
	if err != nil || next != model.PortalLoginDone {
		t.Fatalf("SSO without TOTP: %q %v", next, err)
	}
	f.user("kate", data.RoleCompanyUser, &f.c1, true)
	pw := f.signIn("kate", f.host1, 0)
	f.save(f.c1, cfg)
	if _, err := f.auth.Authenticate(f.ctx, plain, client(f.host1)); err == nil {
		t.Fatal("SSO session without TOTP kept after TOTP after SSO was turned on")
	}
	if _, err := f.auth.Authenticate(f.ctx, pw, client(f.host1)); err != nil {
		t.Fatalf("password session ended: %v", err)
	}
}

// TestPortalSSOSecretAndClientID checks a blank secret is kept only for the
// same provider and client, clearClientSecret removes it, the cached client
// is keyed by the config it was built from, and a client id may be up to
// 255 characters
func TestPortalSSOSecretAndClientID(t *testing.T) {
	f := newPortalSSOFixture(t)
	stored := func() *model.CompanyPortalSSO {
		row, err := f.ssoRepo.GetByCompanyID(f.ctx, f.c1)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	cachedMatches := func() {
		t.Helper()
		row := stored()
		f.sso.mu.Lock()
		c := f.sso.clients[f.c1]
		f.sso.mu.Unlock()
		if c == nil || c.key != clientKey(row) || c.client.OAuth2.ClientSecret != row.ClientSecret {
			t.Fatal("cached client is not the one of the stored config")
		}
	}
	f.save(f.c1, f.oidcConfig())
	cachedMatches()
	// a label change keeps the secret
	cfg := f.oidcConfig()
	cfg.ClientSecret = ""
	cfg.ButtonLabel = "Contoso"
	f.save(f.c1, cfg)
	if stored().ClientSecret != testOIDCSecret {
		t.Fatal("label change lost the secret")
	}
	cachedMatches()
	// a new client without a secret stores none
	cfg.ClientID = "new-client"
	f.save(f.c1, cfg)
	if row := stored(); row.ClientSecret != "" || row.HasClientSecret {
		t.Fatal("old secret kept for a new client")
	}
	cachedMatches()
	// a new issuer without a secret stores none
	f.save(f.c1, f.oidcConfig())
	moved := f.oidcConfig()
	moved.ClientSecret = ""
	moved.IssuerURL = newTestOIDC(t).srv.URL
	f.save(f.c1, moved)
	if stored().ClientSecret != "" {
		t.Fatal("old secret kept for a new issuer")
	}
	// clear removes the secret of the same client
	f.save(f.c1, f.oidcConfig())
	clear := f.oidcConfig()
	clear.ClientSecret = ""
	clear.ClearClientSecret = true
	f.save(f.c1, clear)
	if stored().ClientSecret != "" {
		t.Fatal("clearClientSecret kept the secret")
	}
	cachedMatches()

	long := f.oidcConfig()
	long.ClientID = strings.Repeat("a", 255)
	f.save(f.c1, long)
	if stored().ClientID != long.ClientID {
		t.Fatal("long client id not stored")
	}
	long.ClientID = strings.Repeat("a", 256)
	if _, err := f.sso.Upsert(f.ctx, f.session, &f.c1, long); err == nil {
		t.Fatal("client id over 255 accepted")
	}
}

// TestPortalSSOConfigChangeDuringLogin checks a callback whose config
// changed during the token exchange gets no session and no link, and a
// session refuses itself when the SSO row no longer allows its method
func TestPortalSSOConfigChangeDuringLogin(t *testing.T) {
	f := newPortalSSOFixture(t)
	kim := f.user("kim", data.RoleCompanyUser, &f.c1, true)
	for name, change := range map[string]func(c *model.CompanyPortalSSO){
		"off":    func(c *model.CompanyPortalSSO) { c.Enabled = false },
		"client": func(c *model.CompanyPortalSSO) { c.ClientID = "other-client" },
		"totp":   func(c *model.CompanyPortalSSO) { c.SSORequireTOTP = true },
	} {
		f.save(f.c1, f.oidcConfig())
		changed := f.oidcConfig()
		change(changed)
		f.provider.mu.Lock()
		f.provider.onToken = func() { f.save(f.c1, changed) }
		f.provider.mu.Unlock()
		_, _, err := f.login(f.host1, "sub-kim", "kim@example.test", nil)
		f.provider.mu.Lock()
		f.provider.onToken = nil
		f.provider.mu.Unlock()
		wantReason(t, err, PortalSSOReasonDisabled)
		if f.sessionCount(kim) != 0 || f.ssoID(kim) != "" {
			t.Fatalf("%s: session or link made across a config change", name)
		}
	}

	// sessions check the SSO row on every use
	f.save(f.c1, f.oidcConfig())
	ssoToken, _, err := f.login(f.host1, "sub-kim", "kim@example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.user("lou", data.RoleCompanyUser, &f.c1, true)
	pw := f.signIn("lou", f.host1, 0)
	set := func(values map[string]any) {
		if err := f.db.Model(&database.CompanyPortalSSO{}).Where("company_id = ?", f.c1.String()).Updates(values).Error; err != nil {
			t.Fatal(err)
		}
	}
	set(map[string]any{"enabled": false})
	if _, err := f.auth.Authenticate(f.ctx, ssoToken, client(f.host1)); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("SSO session with SSO off: %v", err)
	}
	set(map[string]any{"enabled": true, "sso_only": true})
	if _, err := f.auth.Authenticate(f.ctx, pw, client(f.host1)); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("password session under SSO only: %v", err)
	}
	if _, err := f.auth.Authenticate(f.ctx, ssoToken, client(f.host1)); err != nil {
		t.Fatalf("SSO session with SSO on: %v", err)
	}
	set(map[string]any{"sso_only": false})
	if _, err := f.auth.Authenticate(f.ctx, pw, client(f.host1)); err != nil {
		t.Fatalf("password session with SSO only off: %v", err)
	}
}

// TestPortalSSODiscoveryFailureCached checks a failed discovery is reused
// for a while and parallel logins share one discovery
func TestPortalSSODiscoveryFailureCached(t *testing.T) {
	f := newPortalSSOFixture(t)
	var mu sync.Mutex
	calls := 0
	release := make(chan struct{})
	f.sso.buildClient = func(ctx context.Context, cfg *model.CompanyPortalSSO) (*sso.OIDCClient, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		<-release
		return nil, errors.New("provider down")
	}
	// stored directly, a save would refuse the broken provider
	if _, err := f.ssoRepo.Upsert(f.ctx, f.c1, f.oidcConfig()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := f.sso.StartLogin(f.ctx, f.host1, "")
			if PortalSSOReason(err) != PortalSSOReasonProviderError {
				t.Errorf("parallel start: %v", err)
			}
		}()
	}
	time.Sleep(300 * time.Millisecond)
	close(release)
	wg.Wait()
	for i := 0; i < 3; i++ {
		if _, _, err := f.sso.StartLogin(f.ctx, f.host1, ""); PortalSSOReason(err) != PortalSSOReasonProviderError {
			t.Fatalf("start: %v", err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("discovery ran %d times", calls)
	}
}

// startShared starts an SSO login on the shared host for an email domain
func (f *portalSSOFixture) startShared(host PortalHost, emailDomain string) *flow {
	f.t.Helper()
	raw, cookie, err := f.sso.StartLogin(f.ctx, host, emailDomain)
	if err != nil {
		f.t.Fatalf("start shared: %v", err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	return newFlow(f.t, u, cookie)
}

// TestPortalSSOSharedHost checks SSO on the shared login host: email
// domains are unique, discover answers by domain, the signed cookie
// carries the company the domain picked, the callback can not be moved to
// another company or host, and a token of another email domain is refused
func TestPortalSSOSharedHost(t *testing.T) {
	f := newPortalSSOFixture(t)
	shared, c3, c4 := f.sharedHost()
	cfg3 := f.oidcConfig()
	cfg3.EmailDomains = []string{" Three.Example. ", "three-alt.example", "three.example"}
	v := f.save(c3, cfg3)
	if strings.Join(v.SSO.EmailDomains, ",") != "three-alt.example,three.example" {
		t.Fatalf("email domains: %v", v.SSO.EmailDomains)
	}
	if v.CallbackURL != "https://clients.test/api/portal/v1/sso/callback/"+c3.String() {
		t.Fatalf("callback URL: %q", v.CallbackURL)
	}
	// a domain belongs to one company, bad names are refused
	for name, domains := range map[string][]string{
		"domain of another company": {"four.example", "THREE.example"},
		"single label":              {"example"},
		"underscore":                {"bad_name.example"},
		"empty label":               {"a..example"},
	} {
		cfg := f.oidcConfig()
		cfg.EmailDomains = domains
		_, err := f.sso.Upsert(f.ctx, f.session, &c4, cfg)
		if !isValidationError(err) {
			t.Errorf("%s: want a validation error, got %v", name, err)
		}
		if name == "domain of another company" && (err == nil || !strings.Contains(err.Error(), "three.example is used by another company")) {
			t.Errorf("the duplicate error must name the domain: %v", err)
		}
	}
	cfg4 := f.oidcConfig()
	cfg4.EmailDomains = []string{"four.example"}
	f.save(c4, cfg4)
	sam := f.user("sam", data.RoleCompanyUser, &c3, false)
	f.setEmail(sam, "sam@three.example")
	tess := f.user("tess", data.RoleCompanyUser, &c4, false)
	f.setEmail(tess, "tess@four.example")

	// discover is for the shared host only and answers by email domain
	if _, err := f.sso.Discover(f.ctx, f.host1, "sam@three.example"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("discover on an own host: %v", err)
	}
	d, err := f.sso.Discover(f.ctx, shared, " Sam@THREE.example ")
	if err != nil || !d.Available || d.LoginURL != "/api/portal/v1/sso/login?domain=three.example" || d.Label == "" {
		t.Fatalf("discover: %+v %v", d, err)
	}
	for _, email := range []string{"x@unknown.example", "garbage", "@three.example", strings.Repeat("a", 400) + "@three.example"} {
		if d, err := f.sso.Discover(f.ctx, shared, email); err != nil || d.Available || d.LoginURL != "" {
			t.Errorf("discover %q: %+v %v", email, d, err)
		}
	}
	if info, err := f.sso.SharedLoginInfo(f.ctx); err != nil || !info.Enabled || !info.Discover {
		t.Fatalf("shared login info: %+v %v", info, err)
	}

	// the cookie carries the company of the domain, signed
	fl := f.startShared(shared, "three.example")
	if got := fl.authURL.Query().Get("redirect_uri"); got != "https://clients.test/api/portal/v1/sso/callback/"+c3.String() {
		t.Fatalf("redirect uri %q", got)
	}
	st, ok := decodeSSOState(fl.cookie)
	if !ok || st.CompanyID != c3.String() || !st.Shared || st.EmailDomain != "three.example" {
		t.Fatalf("state: %+v", st)
	}
	code := f.code(fl, "sub-sam", "sam@three.example", nil)
	token, next, err := f.sso.Callback(f.ctx, client(shared), PortalSSOCallback{CompanyID: fl.company, Cookie: fl.cookie, State: fl.state, Code: code})
	if err != nil || next != model.PortalLoginDone {
		t.Fatalf("shared login: %q %v", next, err)
	}
	if ps, err := f.auth.Authenticate(f.ctx, token, client(shared)); err != nil || ps.CompanyID != c3 {
		t.Fatalf("shared session: %+v %v", ps, err)
	}

	// a cookie changed to another company fails its signature
	fl = f.startShared(shared, "three.example")
	payload, sig, _ := strings.Cut(fl.cookie, ".")
	raw, _ := base64.RawURLEncoding.DecodeString(payload)
	var forged portalSSOState
	_ = json.Unmarshal(raw, &forged)
	forged.CompanyID = c4.String()
	b, _ := json.Marshal(forged)
	code = f.code(fl, "sub-tess", "tess@four.example", nil)
	_, _, err = f.sso.Callback(f.ctx, client(shared), PortalSSOCallback{
		CompanyID: fl.company, Cookie: base64.RawURLEncoding.EncodeToString(b) + "." + sig, State: fl.state, Code: code,
	})
	wantReason(t, err, PortalSSOReasonExpired)

	// a token of another email domain does not sign in, also for a user
	// linked by subject
	fl = f.startShared(shared, "four.example")
	code = f.code(fl, "sub-sam", "sam@three.example", nil)
	_, _, err = f.sso.Callback(f.ctx, client(shared), PortalSSOCallback{CompanyID: fl.company, Cookie: fl.cookie, State: fl.state, Code: code})
	wantReason(t, err, PortalSSOReasonEmailDomain)
	if _, _, err := f.sso.StartLogin(f.ctx, shared, ""); PortalSSOReason(err) != PortalSSOReasonDisabled {
		t.Fatalf("a shared login without an email domain must not start: %v", err)
	}
	fl = f.startShared(shared, "three.example")
	code = f.code(fl, "sub-sam", "sam@four.example", nil)
	_, _, err = f.sso.Callback(f.ctx, client(shared), PortalSSOCallback{CompanyID: fl.company, Cookie: fl.cookie, State: fl.state, Code: code})
	wantReason(t, err, PortalSSOReasonEmailDomain)
	fl = f.startShared(shared, "three.example")
	code = f.code(fl, "sub-sam", "sam@three.example", func(c map[string]any) { c["email_verified"] = false })
	_, _, err = f.sso.Callback(f.ctx, client(shared), PortalSSOCallback{CompanyID: fl.company, Cookie: fl.cookie, State: fl.state, Code: code})
	wantReason(t, err, PortalSSOReasonEmailNotVerified)
	if !strings.Contains(f.audit.String(), `"reasonCode":"email_domain_mismatch"`) {
		t.Fatal("the mismatch must be audited with its reason code")
	}

	// a cookie of an own host is refused on the shared host and back
	f.save(f.c1, f.oidcConfig())
	own := f.start(f.host1)
	code = f.code(own, "sub-sam", "sam@three.example", nil)
	_, _, err = f.sso.Callback(f.ctx, client(shared), PortalSSOCallback{CompanyID: own.company, Cookie: own.cookie, State: own.state, Code: code})
	wantReason(t, err, PortalSSOReasonFailed)
	fl = f.startShared(shared, "three.example")
	code = f.code(fl, "sub-sam", "sam@three.example", nil)
	_, _, err = f.sso.Callback(f.ctx, client(PortalHost{Host: "clients.test", CompanyID: c3}), PortalSSOCallback{CompanyID: fl.company, Cookie: fl.cookie, State: fl.state, Code: code})
	wantReason(t, err, PortalSSOReasonFailed)

	// SSO only refuses password login on the shared host as well
	cfg4.SSOOnly = true
	f.save(c4, cfg4)
	if _, _, err := f.auth.Login(f.ctx, client(shared), "tess", testPortalPassword, ""); !errors.Is(err, ErrPortalInvalidCredentials) {
		t.Fatalf("SSO only password login: %v", err)
	}

	// a company that leaves the shared host is no longer found
	own3 := f.domainOfType("portal.c3.test", model.DomainTypePortal, &c3)
	if _, err := f.policy.Upsert(f.ctx, f.session, &c3, &model.CompanyPortalPolicy{Enabled: boolp(true), DomainID: &own3}); err != nil {
		t.Fatal(err)
	}
	if d, err := f.sso.Discover(f.ctx, shared, "sam@three.example"); err != nil || d.Available {
		t.Fatalf("discover after the company left: %+v %v", d, err)
	}
	if _, _, err := f.sso.StartLogin(f.ctx, shared, "three.example"); PortalSSOReason(err) != PortalSSOReasonDisabled {
		t.Fatalf("start after the company left: %v", err)
	}
	// deleting the config removes its email domains
	if err := f.sso.Delete(f.ctx, f.session, &c4); err != nil {
		t.Fatal(err)
	}
	if owners, err := f.ssoRepo.GetEmailDomainOwners(f.ctx, []string{"four.example"}); err != nil || len(owners) != 0 {
		t.Fatalf("domains after delete: %v %v", owners, err)
	}
}

// TestPortalSSOCallbackBoundToCompany checks the mix up attack on the
// shared host: the provider of company A sends a user of company B on to
// the provider of B, which answers to the callback of B. The callback of B
// with the cookie of A is refused before any token request, so the code of
// B never reaches the token endpoint of A. A provider iss that is not the
// issuer of the cookie company is refused the same way.
func TestPortalSSOCallbackBoundToCompany(t *testing.T) {
	f := newPortalSSOFixture(t)
	shared, victim, attacker := f.sharedHost()
	cfgB := f.oidcConfig()
	cfgB.EmailDomains = []string{"b.example"}
	f.save(victim, cfgB)
	evil := newTestOIDC(t)
	cfgA := f.oidcConfig()
	cfgA.IssuerURL = evil.srv.URL
	cfgA.EmailDomains = []string{"a.example"}
	f.save(attacker, cfgA)
	bob := f.user("bob", data.RoleCompanyUser, &victim, false)
	f.setEmail(bob, "bob@b.example")

	// the user follows the login of A and so holds the cookie of A
	fl := f.startShared(shared, "a.example")
	if fl.company != attacker.String() {
		t.Fatalf("callback company %q", fl.company)
	}
	code := f.code(fl, "sub-bob", "bob@b.example", nil)
	_, _, err := f.sso.Callback(f.ctx, client(shared), PortalSSOCallback{
		CompanyID: victim.String(), Cookie: fl.cookie, State: fl.state, Code: code,
	})
	wantReason(t, err, PortalSSOReasonFailed)
	for _, bad := range []string{"", "garbage", uuid.NewString()} {
		_, _, err := f.sso.Callback(f.ctx, client(shared), PortalSSOCallback{
			CompanyID: bad, Cookie: fl.cookie, State: fl.state, Code: code,
		})
		wantReason(t, err, PortalSSOReasonFailed)
	}
	if !strings.Contains(f.audit.String(), `"reason":"otherCompanyCallback"`) {
		t.Fatal("the refusal must be audited with its reason")
	}
	// on an own host the path must name the company of the host too
	f.save(f.c1, f.oidcConfig())
	own := f.start(f.host1)
	ownCode := f.code(own, "sub-bob", "bob@b.example", nil)
	_, _, err = f.sso.Callback(f.ctx, client(f.host1), PortalSSOCallback{
		CompanyID: f.c2.String(), Cookie: own.cookie, State: own.state, Code: ownCode,
	})
	wantReason(t, err, PortalSSOReasonFailed)

	// an iss of another provider is refused, the issuer of the company works
	fl = f.startShared(shared, "b.example")
	code = f.code(fl, "sub-bob", "bob@b.example", nil)
	_, _, err = f.sso.Callback(f.ctx, client(shared), PortalSSOCallback{
		CompanyID: fl.company, Cookie: fl.cookie, State: fl.state, Code: code, Issuer: evil.srv.URL,
	})
	wantReason(t, err, PortalSSOReasonFailed)
	if !strings.Contains(f.audit.String(), `"reason":"issuerMismatch"`) {
		t.Fatal("the iss refusal must be audited with its reason")
	}
	if evil.tokens != 0 || f.provider.tokens != 0 {
		t.Fatalf("token endpoints called: attacker %d, victim %d", evil.tokens, f.provider.tokens)
	}
	token, next, err := f.sso.Callback(f.ctx, client(shared), PortalSSOCallback{
		CompanyID: fl.company, Cookie: fl.cookie, State: fl.state, Code: code, Issuer: f.provider.srv.URL,
	})
	if err != nil || token == "" || next != model.PortalLoginDone || fl.company != victim.String() {
		t.Fatalf("login with the right iss: %q %v", next, err)
	}
	if evil.tokens != 0 {
		t.Fatalf("attacker token endpoint called %d times", evil.tokens)
	}
}

// TestPortalSSOSharedHostEmailDomains checks a company on the shared login
// host can not have SSO only without an email domain, as no one of it could
// sign in, that SSO on without one is shown, and that the shared login page
// offers SSO only for companies there with the portal on
func TestPortalSSOSharedHostEmailDomains(t *testing.T) {
	f := newPortalSSOFixture(t)
	_, c3, c4 := f.sharedHost()
	sharedInfo := func() bool {
		t.Helper()
		info, err := f.sso.SharedLoginInfo(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return info.Enabled
	}
	only := f.oidcConfig()
	only.SSOOnly = true
	if _, err := f.sso.Upsert(f.ctx, f.session, &c3, only); !isValidationError(err) || !strings.Contains(err.Error(), "emailDomains") {
		t.Fatalf("SSO only without an email domain on the shared host: %v", err)
	}
	if row, err := f.ssoRepo.GetByCompanyID(f.ctx, c3); err == nil && row.SSOOnly {
		t.Fatal("the refused config was stored")
	}
	v := f.save(c3, f.oidcConfig())
	if !v.NoEmailDomainOnSharedHost {
		t.Fatal("SSO on without an email domain on the shared host must be shown")
	}
	if sharedInfo() {
		t.Fatal("shared login offers SSO with no email domain")
	}
	only.EmailDomains = []string{"three.example"}
	if v := f.save(c3, only); v.NoEmailDomainOnSharedHost {
		t.Fatal("flag set with an email domain")
	}
	if !sharedInfo() {
		t.Fatal("shared login misses SSO")
	}
	// the last email domain can not go while SSO only
	only.EmailDomains = nil
	if _, err := f.sso.Upsert(f.ctx, f.session, &c3, only); !isValidationError(err) {
		t.Fatalf("removing the last email domain under SSO only: %v", err)
	}
	if d, _ := f.ssoRepo.GetEmailDomains(f.ctx, c3); len(d) != 1 {
		t.Fatalf("email domains after the refused save: %v", d)
	}
	// an own login host needs no email domain
	if v := f.save(f.c1, func() *model.CompanyPortalSSO { c := f.oidcConfig(); c.SSOOnly = true; return c }()); v.NoEmailDomainOnSharedHost {
		t.Fatal("flag set for an own login host")
	}

	// only companies on the shared host with the portal on count
	if err := f.sso.Delete(f.ctx, f.session, &c3); err != nil {
		t.Fatal(err)
	}
	own := f.oidcConfig()
	own.EmailDomains = []string{"one.example"}
	f.save(f.c1, own)
	if sharedInfo() {
		t.Fatal("an own host company makes the shared login offer SSO")
	}
	if _, err := f.policy.Upsert(f.ctx, f.session, &c4, &model.CompanyPortalPolicy{
		Enabled: boolp(false), UseSharedHost: boolp(true),
	}); err != nil {
		t.Fatal(err)
	}
	four := f.oidcConfig()
	four.EmailDomains = []string{"four.example"}
	f.save(c4, four)
	if sharedInfo() {
		t.Fatal("a company with the portal off makes the shared login offer SSO")
	}
	if _, err := f.policy.Upsert(f.ctx, f.session, &c4, &model.CompanyPortalPolicy{
		Enabled: boolp(true), UseSharedHost: boolp(true),
	}); err != nil {
		t.Fatal(err)
	}
	if !sharedInfo() {
		t.Fatal("shared login misses SSO of a company on it")
	}
}

// TestPortalSSOSharedHostNetwork checks SSO on the shared host keeps to the
// network filters of the company the email domain picks: a refused visitor
// gets the unknown domain answer at discover and at the start, and the
// callback refuses it
func TestPortalSSOSharedHostNetwork(t *testing.T) {
	f := newPortalSSOFixture(t)
	shared, c3, _ := f.sharedHost()
	cfg := f.oidcConfig()
	cfg.EmailDomains = []string{"three.example"}
	f.save(c3, cfg)
	sam := f.user("sam", data.RoleCompanyUser, &c3, false)
	f.setEmail(sam, "sam@three.example")
	office := f.filter("office", true, "198.51.100.0/24", &c3)
	list := []uuid.UUID{office}
	if _, err := f.policy.Upsert(f.ctx, f.session, &c3, &model.CompanyPortalPolicy{
		Enabled: boolp(true), UseSharedHost: boolp(true), AllowDenyIDs: &list,
	}); err != nil {
		t.Fatal(err)
	}
	inside, outside := f.visit("198.51.100.9"), f.visit(testPortalIP)
	unknown, err := f.sso.Discover(outside, shared, "x@unknown.example")
	if err != nil {
		t.Fatal(err)
	}
	if d, err := f.sso.Discover(outside, shared, "sam@three.example"); err != nil || *d != *unknown {
		t.Fatalf("refused visitor must get the unknown domain answer: %+v %v", d, err)
	}
	if _, _, err := f.sso.StartLogin(outside, shared, "three.example"); PortalSSOReason(err) != PortalSSOReasonDisabled {
		t.Fatalf("refused visitor start: %v", err)
	}
	if d, err := f.sso.Discover(inside, shared, "sam@three.example"); err != nil || !d.Available {
		t.Fatalf("allowed visitor discover: %+v %v", d, err)
	}
	// started from an allowed network, finished from a refused one
	f.ctx = inside
	fl := f.startShared(shared, "three.example")
	code := f.code(fl, "sub-sam", "sam@three.example", nil)
	token, _, err := f.sso.Callback(outside, client(shared), PortalSSOCallback{CompanyID: fl.company, Cookie: fl.cookie, State: fl.state, Code: code})
	if token != "" || PortalSSOReason(err) != PortalSSOReasonNoAccount {
		t.Fatalf("refused visitor callback: %q %v", token, err)
	}
	if n := f.sessionCount(sam); n != 0 {
		t.Fatalf("a refused callback must make no session, %d", n)
	}
}
