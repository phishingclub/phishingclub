package model

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/validate"
)

// portal SSO presets
const (
	PortalSSOPresetOIDC  = "oidc"
	PortalSSOPresetEntra = "entra"
)

// PortalSSODefaultScopes are asked for when no scopes are set
const PortalSSODefaultScopes = "openid email profile"

// PortalSSODefaultLabel is the login button text when none is set
const PortalSSODefaultLabel = "Sign in with SSO"

// portalSSOMaxLabel is the longest button label in characters
const portalSSOMaxLabel = 40

// PortalSSOMaxClientID is the longest client id
const PortalSSOMaxClientID = 255

// portal SSO field names, as in the JSON
const (
	PortalSSOFieldPreset       = "preset"
	PortalSSOFieldIssuerURL    = "issuerURL"
	PortalSSOFieldTenantID     = "tenantID"
	PortalSSOFieldClientID     = "clientID"
	PortalSSOFieldClientSecret = "clientSecret"
	PortalSSOFieldScopes       = "scopes"
	PortalSSOFieldACRValues    = "acrValues"
	PortalSSOFieldButtonLabel  = "buttonLabel"
	PortalSSOFieldSSOOnly      = "ssoOnly"
	PortalSSOFieldEmailDomains = "emailDomains"
)

// PortalSSOMaxEmailDomains is the most email domains of one company
const PortalSSOMaxEmailDomains = 50

// CompanyPortalSSO is the OpenID Connect provider of the company admins of
// one company. ClientSecret is never sent to a client: HasClientSecret
// tells whether one is stored. A blank ClientSecret on save keeps the stored
// one while the provider and client stay the same; ClearClientSecret removes
// it.
type CompanyPortalSSO struct {
	ID              *uuid.UUID `json:"id"`
	CreatedAt       *time.Time `json:"createdAt"`
	UpdatedAt       *time.Time `json:"updatedAt"`
	CompanyID       *uuid.UUID `json:"companyID"`
	Enabled         bool       `json:"enabled"`
	Preset          string     `json:"preset"`
	IssuerURL       string     `json:"issuerURL"`
	TenantID        string     `json:"tenantID"`
	ClientID        string     `json:"clientID"`
	ClientSecret    string     `json:"-"`
	HasClientSecret bool       `json:"hasClientSecret"`
	// ClearClientSecret asks a save to remove the stored secret
	ClearClientSecret bool   `json:"-"`
	Scopes            string `json:"scopes"`
	ACRValues         string `json:"acrValues"`
	ButtonLabel       string `json:"buttonLabel"`
	SSOOnly           bool   `json:"ssoOnly"`
	SSORequireTOTP    bool   `json:"ssoRequireTOTP"`
	// EmailDomains pick this company on the shared login host: a user who
	// types an email of one of them signs in with this SSO. Each domain
	// belongs to one company. Stored in their own table.
	EmailDomains []string `json:"emailDomains"`
}

// CompanyPortalSSOView is the admin answer: the stored config, nil when
// none is stored, and the callback URL to register at the provider, empty
// while the company has no login host. NoEmailDomainOnSharedHost tells SSO
// is on for a company on the shared login host without an email domain, so
// no one of it can start SSO there.
type CompanyPortalSSOView struct {
	SSO                       *CompanyPortalSSO `json:"sso"`
	CallbackURL               string            `json:"callbackURL"`
	NoEmailDomainOnSharedHost bool              `json:"noEmailDomainOnSharedHost"`
}

// PortalSSOTestResult is the answer of a provider test
type PortalSSOTestResult struct {
	OK     bool   `json:"ok"`
	Issuer string `json:"issuer"`
	Error  string `json:"error"`
}

// PortalSSOLoginInfo is what the login page needs to know of SSO. On the
// shared login host before sign in Discover is true: the page asks for an
// email and the discover route tells whether its domain signs in with SSO;
// Enabled then tells whether any company there has SSO.
type PortalSSOLoginInfo struct {
	Enabled  bool   `json:"enabled"`
	Label    string `json:"label"`
	SSOOnly  bool   `json:"ssoOnly"`
	Discover bool   `json:"discover"`
}

// PortalSSODiscovery is the answer of the shared host SSO discover route:
// whether the email domain signs in with SSO, the button label, whether
// password login is refused for it, and the URL that starts the login
type PortalSSODiscovery struct {
	Available bool   `json:"available"`
	Label     string `json:"label"`
	SSOOnly   bool   `json:"ssoOnly"`
	LoginURL  string `json:"loginURL"`
}

// PortalSSOLoginPath is the path that starts an SSO login on a portal host
const PortalSSOLoginPath = "/api/portal/v1/sso/login"

// PortalSSODiscoverLoginURL is the start URL of an SSO login on the shared
// host for an email domain
func PortalSSODiscoverLoginURL(emailDomain string) string {
	q := url.Values{}
	q.Set("domain", emailDomain)
	return PortalSSOLoginPath + "?" + q.Encode()
}

// NormalizePortalEmailDomain lowercases a domain and drops spaces and one
// trailing dot
func NormalizePortalEmailDomain(d string) string {
	return NormalizeDomainName(d)
}

// ValidatePortalEmailDomain accepts a plain host name with at least two
// labels
func ValidatePortalEmailDomain(d string) error {
	if err := domainNameFormat(d); err != nil {
		return err
	}
	if !strings.Contains(d, ".") {
		return errors.New("must have at least two labels")
	}
	return nil
}

// EmailDomainOf returns the normalized domain of an email address, empty
// when it has none or it is not a valid domain
func EmailDomainOf(email string) string {
	email = strings.TrimSpace(email)
	at := strings.LastIndexByte(email, '@')
	if at <= 0 || at == len(email)-1 {
		return ""
	}
	d := NormalizePortalEmailDomain(email[at+1:])
	if ValidatePortalEmailDomain(d) != nil {
		return ""
	}
	return d
}

// PortalSSOCallbackPath is the path of the SSO callback on a portal host,
// followed by "/" and the company id
const PortalSSOCallbackPath = "/api/portal/v1/sso/callback"

// PortalSSOCallbackURL is the redirect URL of a company on a portal host.
// The company is in the path, so each company on the shared host has its
// own callback and a provider can not send its answer to the callback of
// another company.
func PortalSSOCallbackURL(host string, companyID uuid.UUID) string {
	return (&url.URL{Scheme: "https", Host: host, Path: PortalSSOCallbackPath + "/" + companyID.String()}).String()
}

// EntraIssuerURL is the issuer of an Entra ID tenant. It pins the tenant:
// a token of any other tenant has another issuer.
func EntraIssuerURL(tenantID string) string {
	return "https://login.microsoftonline.com/" + tenantID + "/v2.0"
}

// IsEntraMultiTenant reports whether a tenant value names more than one
// tenant, which would let any Entra account sign in
func IsEntraMultiTenant(tenantID string) bool {
	switch strings.ToLower(strings.TrimSpace(tenantID)) {
	case "common", "organizations", "consumers":
		return true
	}
	return false
}

// ScopesOrDefault returns the scopes, or the default when none are set
func (s *CompanyPortalSSO) ScopesOrDefault() string {
	if v := strings.TrimSpace(s.Scopes); v != "" {
		return v
	}
	return PortalSSODefaultScopes
}

// LabelOrDefault returns the button label, or the default
func (s *CompanyPortalSSO) LabelOrDefault() string {
	if v := strings.TrimSpace(s.ButtonLabel); v != "" {
		return v
	}
	return PortalSSODefaultLabel
}

// Normalize trims the fields, fills the defaults and, for entra, builds the
// issuer from the tenant
func (s *CompanyPortalSSO) Normalize() {
	s.Preset = strings.ToLower(strings.TrimSpace(s.Preset))
	if s.Preset == "" {
		s.Preset = PortalSSOPresetOIDC
	}
	s.IssuerURL = strings.TrimSpace(s.IssuerURL)
	s.TenantID = strings.ToLower(strings.TrimSpace(s.TenantID))
	s.ClientID = strings.TrimSpace(s.ClientID)
	s.Scopes = strings.Join(strings.Fields(s.Scopes), " ")
	if s.Scopes == "" {
		s.Scopes = PortalSSODefaultScopes
	}
	s.ACRValues = strings.Join(strings.Fields(s.ACRValues), " ")
	s.ButtonLabel = strings.TrimSpace(s.ButtonLabel)
	if s.ButtonLabel == "" {
		s.ButtonLabel = PortalSSODefaultLabel
	}
	domains := make([]string, 0, len(s.EmailDomains))
	for _, d := range s.EmailDomains {
		d = NormalizePortalEmailDomain(d)
		if d != "" && !slices.Contains(domains, d) {
			domains = append(domains, d)
		}
	}
	slices.Sort(domains)
	s.EmailDomains = domains
	switch s.Preset {
	case PortalSSOPresetEntra:
		s.IssuerURL = ""
		if s.TenantID != "" {
			s.IssuerURL = EntraIssuerURL(s.TenantID)
		}
	case PortalSSOPresetOIDC:
		s.TenantID = ""
	}
}

// Validate checks a normalized config. An enabled config needs its
// provider fields; SSO only needs SSO enabled.
func (s *CompanyPortalSSO) Validate() error {
	if s.Preset != PortalSSOPresetOIDC && s.Preset != PortalSSOPresetEntra {
		return validate.WrapErrorWithField(errors.New("must be oidc or entra"), PortalSSOFieldPreset)
	}
	if s.Preset == PortalSSOPresetEntra {
		if IsEntraMultiTenant(s.TenantID) {
			return validate.WrapErrorWithField(
				errors.New("must be the id of one tenant, common, organizations and consumers are not allowed"),
				PortalSSOFieldTenantID,
			)
		}
		if s.TenantID != "" {
			id, err := uuid.Parse(s.TenantID)
			if err != nil || id.String() != s.TenantID {
				return validate.WrapErrorWithField(errors.New("must be a tenant id (GUID)"), PortalSSOFieldTenantID)
			}
		} else if s.Enabled {
			return validate.WrapErrorWithField(errors.New("is required"), PortalSSOFieldTenantID)
		}
	}
	if s.IssuerURL != "" {
		if err := validatePortalSSOIssuer(s.IssuerURL); err != nil {
			return validate.WrapErrorWithField(err, PortalSSOFieldIssuerURL)
		}
	} else if s.Enabled {
		return validate.WrapErrorWithField(errors.New("is required"), PortalSSOFieldIssuerURL)
	}
	if len(s.ClientID) > PortalSSOMaxClientID || !isPrintableASCII(s.ClientID) {
		return validate.WrapErrorWithField(errors.New("must be at most 255 characters"), PortalSSOFieldClientID)
	}
	if s.ClientID == "" && s.Enabled {
		return validate.WrapErrorWithField(errors.New("is required"), PortalSSOFieldClientID)
	}
	if len(s.ClientSecret) > 1024 || !isPrintableASCII(s.ClientSecret) {
		return validate.WrapErrorWithField(errors.New("is not valid"), PortalSSOFieldClientSecret)
	}
	if len(s.Scopes) > 1024 || !isPrintableASCII(s.Scopes) {
		return validate.WrapErrorWithField(errors.New("is not valid"), PortalSSOFieldScopes)
	}
	hasOpenID := false
	for _, scope := range strings.Fields(s.Scopes) {
		if scope == "openid" {
			hasOpenID = true
		}
	}
	if !hasOpenID {
		return validate.WrapErrorWithField(errors.New("must include openid"), PortalSSOFieldScopes)
	}
	if len(s.ACRValues) > 1024 || !isPrintableASCII(s.ACRValues) {
		return validate.WrapErrorWithField(errors.New("is not valid"), PortalSSOFieldACRValues)
	}
	if n := utf8.RuneCountInString(s.ButtonLabel); n < 1 || n > portalSSOMaxLabel || !isPlainLabel(s.ButtonLabel) {
		return validate.WrapErrorWithField(
			errors.New("must be 1 to 40 characters of plain text"),
			PortalSSOFieldButtonLabel,
		)
	}
	if s.SSOOnly && !s.Enabled {
		return validate.WrapErrorWithField(errors.New("needs SSO enabled"), PortalSSOFieldSSOOnly)
	}
	if len(s.EmailDomains) > PortalSSOMaxEmailDomains {
		return validate.WrapErrorWithField(
			fmt.Errorf("at most %d domains", PortalSSOMaxEmailDomains),
			PortalSSOFieldEmailDomains,
		)
	}
	for _, d := range s.EmailDomains {
		if err := ValidatePortalEmailDomain(d); err != nil {
			return validate.WrapErrorWithField(
				fmt.Errorf("%q %s", truncateForError(d), err.Error()),
				PortalSSOFieldEmailDomains,
			)
		}
	}
	return nil
}

// truncateForError keeps an echoed value short and printable
func truncateForError(v string) string {
	out := make([]rune, 0, 64)
	for _, r := range v {
		if len(out) == 64 {
			break
		}
		if unicode.IsPrint(r) {
			out = append(out, r)
		}
	}
	return string(out)
}

// validatePortalSSOIssuer accepts an absolute http or https URL without
// user info, query or fragment
func validatePortalSSOIssuer(raw string) error {
	if len(raw) > 1024 || !isPrintableASCII(raw) || strings.Contains(raw, " ") {
		return errors.New("is not a valid URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("must be an http or https URL without query")
	}
	return nil
}

// isPrintableASCII reports whether every byte is printable ASCII
func isPrintableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// isPlainLabel refuses control characters and markup characters
func isPlainLabel(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == '<' || r == '>' || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

// ToDBMap returns the stored fields. A blank secret is stored blank, the
// service fills in the stored one when it is to be kept.
func (s *CompanyPortalSSO) ToDBMap() map[string]any {
	m := map[string]any{
		"enabled":          s.Enabled,
		"preset":           s.Preset,
		"issuer_url":       s.IssuerURL,
		"tenant_id":        s.TenantID,
		"client_id":        s.ClientID,
		"client_secret":    s.ClientSecret,
		"scopes":           s.Scopes,
		"acr_values":       s.ACRValues,
		"button_label":     s.ButtonLabel,
		"sso_only":         s.SSOOnly,
		"sso_require_totp": s.SSORequireTOTP,
	}
	return m
}
