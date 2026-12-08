package model

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/validate"
)

// portal results detail levels, from least to most
const (
	PortalResultsAggregate = "aggregate"
	PortalResultsGrouped   = "grouped"
	PortalResultsNamed     = "named"
)

// portal policy sources, where a resolved value comes from
const (
	PortalPolicySourceCompany = "company"
	PortalPolicySourceGlobal  = "global"
	PortalPolicySourceBuiltin = "builtin"
)

// when the campaign details are shown on the portal: never, once the
// campaign is closed, or always
const (
	PortalCampaignDetailsOff        = "off"
	PortalCampaignDetailsAfterClose = "afterClose"
	PortalCampaignDetailsAlways     = "always"
)

// portal policy field names, as in the JSON and the sources map
const (
	PortalPolicyFieldEnabled           = "enabled"
	PortalPolicyFieldDomainID          = "domainID"
	PortalPolicyFieldUseSharedHost     = "useSharedHost"
	PortalPolicyFieldSharedDomainID    = "sharedDomainID"
	PortalPolicyFieldResultsDetail     = "resultsDetail"
	PortalPolicyFieldShowUpcoming      = "showUpcoming"
	PortalPolicyFieldShowEventTimes    = "showEventTimes"
	PortalPolicyFieldShowEventClient   = "showEventClient"
	PortalPolicyFieldShowTestCampaigns = "showTestCampaigns"
	PortalPolicyFieldCampaignDetails   = "campaignDetails"
	PortalPolicyFieldViewPrograms      = "viewPrograms"
	PortalPolicyFieldViewRecipients    = "viewRecipients"
	PortalPolicyFieldDownloadReports   = "downloadReports"
	PortalPolicyFieldAllowListing      = "allowListing"
	PortalPolicyFieldAllowDenyIDs      = "allowDenyIDs"
)

// PortalMaxAllowDenies is the most network filters a policy row may list
const PortalMaxAllowDenies = 50

// built in values of the portal policy, used when neither the company nor
// the global row sets a field
const (
	portalBuiltinEnabled           = false // enabled is only set on a company row
	portalBuiltinResultsDetail     = PortalResultsAggregate
	portalBuiltinShowUpcoming      = true
	portalBuiltinShowEventTimes    = true
	portalBuiltinShowEventClient   = false
	portalBuiltinShowTestCampaigns = false
	portalBuiltinCampaignDetails   = PortalCampaignDetailsAlways
	portalBuiltinViewPrograms      = true
	portalBuiltinViewRecipients    = true
	portalBuiltinDownloadReports   = true
	portalBuiltinAllowListing      = true
)

// CompanyPortalPolicy is a stored portal policy row: the global default when
// CompanyID is nil, else the override of one company. A nil field is not
// set on this level and is taken from the level above: a company takes it
// from the global row, the global row from the built in values. Enabled,
// DomainID and UseSharedHost are only set on company rows and are never
// inherited: a portal is on only when its company turns it on with a login
// host, its own (DomainID) or the shared one (UseSharedHost).
// SharedDomainID is only set on the global row, by the shared login host
// setting. AllowDenyIDs are the network filters: nil is not set, an empty
// list sets no filter.
type CompanyPortalPolicy struct {
	ID        *uuid.UUID `json:"id"`
	CreatedAt *time.Time `json:"createdAt"`
	UpdatedAt *time.Time `json:"updatedAt"`
	CompanyID *uuid.UUID `json:"companyID"`

	Enabled           *bool      `json:"enabled"`
	DomainID          *uuid.UUID `json:"domainID"`
	UseSharedHost     *bool      `json:"useSharedHost"`
	SharedDomainID    *uuid.UUID `json:"sharedDomainID"`
	ResultsDetail     *string    `json:"resultsDetail"`
	ShowUpcoming      *bool      `json:"showUpcoming"`
	ShowEventTimes    *bool      `json:"showEventTimes"`
	ShowEventClient   *bool      `json:"showEventClient"`
	ShowTestCampaigns *bool      `json:"showTestCampaigns"`
	CampaignDetails   *string    `json:"campaignDetails"`
	ViewPrograms      *bool      `json:"viewPrograms"`
	ViewRecipients    *bool      `json:"viewRecipients"`
	DownloadReports   *bool      `json:"downloadReports"`
	AllowListing      *bool      `json:"allowListing"`
	// filled from the allow deny link table, not a column
	AllowDenyIDs *[]uuid.UUID `json:"allowDenyIDs"`
}

// IsPortalResultsDetail reports whether v is a known results detail level
func IsPortalResultsDetail(v string) bool {
	switch v {
	case PortalResultsAggregate, PortalResultsGrouped, PortalResultsNamed:
		return true
	}
	return false
}

// IsPortalCampaignDetails reports whether v is a known campaign details
// choice
func IsPortalCampaignDetails(v string) bool {
	switch v {
	case PortalCampaignDetailsOff, PortalCampaignDetailsAfterClose, PortalCampaignDetailsAlways:
		return true
	}
	return false
}

// Validate checks the fields of a row on their own. isCompanyRow tells if
// the row is a company override; only those may set enabled and a login
// host. The login host of a portal turned on is checked by
// ValidateLoginHost, the dependent fields by ValidatePortalPolicyDependents;
// both need the global row.
func (p *CompanyPortalPolicy) Validate(isCompanyRow bool) error {
	if p.Enabled != nil && !isCompanyRow {
		return validate.WrapErrorWithField(
			errors.New("is set per company"),
			PortalPolicyFieldEnabled,
		)
	}
	if p.UseSharedHost != nil && !isCompanyRow {
		return validate.WrapErrorWithField(
			errors.New("is set per company"),
			PortalPolicyFieldUseSharedHost,
		)
	}
	if p.SharedDomainID != nil {
		return validate.WrapErrorWithField(
			errors.New("is set with the shared login host setting"),
			PortalPolicyFieldSharedDomainID,
		)
	}
	if p.UsesSharedHost() && p.DomainID != nil {
		return validate.WrapErrorWithField(
			errors.New("clear the own login host to use the shared login host"),
			PortalPolicyFieldUseSharedHost,
		)
	}
	if p.ResultsDetail != nil && !IsPortalResultsDetail(*p.ResultsDetail) {
		return validate.WrapErrorWithField(
			errors.New("must be aggregate, grouped or named"),
			PortalPolicyFieldResultsDetail,
		)
	}
	if p.CampaignDetails != nil && !IsPortalCampaignDetails(*p.CampaignDetails) {
		return validate.WrapErrorWithField(
			errors.New("must be off, afterClose or always"),
			PortalPolicyFieldCampaignDetails,
		)
	}
	if p.AllowDenyIDs != nil {
		if len(*p.AllowDenyIDs) > PortalMaxAllowDenies {
			return validate.WrapErrorWithField(
				fmt.Errorf("at most %d filters", PortalMaxAllowDenies),
				PortalPolicyFieldAllowDenyIDs,
			)
		}
		for _, id := range *p.AllowDenyIDs {
			if id == uuid.Nil {
				return validate.WrapErrorWithField(errors.New("is not a valid id"), PortalPolicyFieldAllowDenyIDs)
			}
		}
	}
	if p.DomainID != nil {
		if !isCompanyRow {
			return validate.WrapErrorWithField(
				errors.New("can only be set for a company"),
				PortalPolicyFieldDomainID,
			)
		}
		if *p.DomainID == uuid.Nil {
			return validate.WrapErrorWithField(errors.New("is not a valid id"), PortalPolicyFieldDomainID)
		}
	}
	return nil
}

// UsesSharedHost reports whether the company row picks the shared login
// host
func (p *CompanyPortalPolicy) UsesSharedHost() bool {
	return p.UseSharedHost != nil && *p.UseSharedHost
}

// HasLoginHost reports whether the row names a login host for its company:
// its own, or the shared one while sharedHostSet tells a shared login host
// is set. A portal may only be turned on when it does.
func (p *CompanyPortalPolicy) HasLoginHost(sharedHostSet bool) bool {
	return p.DomainID != nil || (sharedHostSet && p.UsesSharedHost())
}

// ValidateLoginHost checks the login host of a company row against the
// global row: the shared login host is only picked while one is set, and a
// portal turned on needs a login host
func (p *CompanyPortalPolicy) ValidateLoginHost(global *CompanyPortalPolicy) error {
	sharedHostSet := global != nil && global.SharedDomainID != nil
	if p.UsesSharedHost() && !sharedHostSet {
		return validate.WrapErrorWithField(
			errors.New("no shared login host is set"),
			PortalPolicyFieldUseSharedHost,
		)
	}
	if p.Enabled != nil && *p.Enabled && !p.HasLoginHost(sharedHostSet) {
		return validate.WrapErrorWithField(
			errors.New("pick a login host before turning the portal on"),
			PortalPolicyFieldDomainID,
		)
	}
	return nil
}

// ToDBMap returns every editable field, a nil field is stored as NULL. The
// network filters themselves are stored in their link table.
func (p *CompanyPortalPolicy) ToDBMap() map[string]any {
	var domainID any
	if p.DomainID != nil {
		domainID = p.DomainID.String()
	}
	var allowDenySet any
	if p.AllowDenyIDs != nil {
		allowDenySet = true
	}
	return map[string]any{
		"enabled":             p.Enabled,
		"domain_id":           domainID,
		"use_shared_host":     p.UseSharedHost,
		"results_detail":      p.ResultsDetail,
		"show_upcoming":       p.ShowUpcoming,
		"show_event_times":    p.ShowEventTimes,
		"show_event_client":   p.ShowEventClient,
		"show_test_campaigns": p.ShowTestCampaigns,
		"campaign_details":    p.CampaignDetails,
		"view_programs":       p.ViewPrograms,
		"view_recipients":     p.ViewRecipients,
		"download_reports":    p.DownloadReports,
		"allow_listing":       p.AllowListing,
		"allow_deny_set":      allowDenySet,
	}
}

// ResolvedPortalPolicy is the policy that applies to a company, every field
// filled. Sources names where each field comes from. AllowDenyIDs are the
// network filters of the portal, empty when there are none. DomainID is the own
// login host of the company, nil when it has none. UseSharedHost tells the
// company signs in on the shared login host. LoginDomainID is the login
// host in use: the own one, or the shared one while one is set; nil when
// there is none.
type ResolvedPortalPolicy struct {
	CompanyID         *uuid.UUID        `json:"companyID"`
	Enabled           bool              `json:"enabled"`
	DomainID          *uuid.UUID        `json:"domainID"`
	UseSharedHost     bool              `json:"useSharedHost"`
	LoginDomainID     *uuid.UUID        `json:"loginDomainID"`
	ResultsDetail     string            `json:"resultsDetail"`
	ShowUpcoming      bool              `json:"showUpcoming"`
	ShowEventTimes    bool              `json:"showEventTimes"`
	ShowEventClient   bool              `json:"showEventClient"`
	ShowTestCampaigns bool              `json:"showTestCampaigns"`
	CampaignDetails   string            `json:"campaignDetails"`
	ViewPrograms      bool              `json:"viewPrograms"`
	ViewRecipients    bool              `json:"viewRecipients"`
	DownloadReports   bool              `json:"downloadReports"`
	AllowListing      bool              `json:"allowListing"`
	AllowDenyIDs      []uuid.UUID       `json:"allowDenyIDs"`
	Sources           map[string]string `json:"sources"`
}

// AllowsGrouped reports whether results by group may be shown
func (r *ResolvedPortalPolicy) AllowsGrouped() bool {
	return r.ResultsDetail == PortalResultsGrouped || r.ResultsDetail == PortalResultsNamed
}

// AllowsNamed reports whether results per recipient may be shown
func (r *ResolvedPortalPolicy) AllowsNamed() bool {
	return r.ResultsDetail == PortalResultsNamed
}

// AllowsCampaignDetails reports whether the details of a campaign may be
// shown, closed telling if the campaign is closed
func (r *ResolvedPortalPolicy) AllowsCampaignDetails(closed bool) bool {
	switch r.CampaignDetails {
	case PortalCampaignDetailsAlways:
		return true
	case PortalCampaignDetailsAfterClose:
		return closed
	}
	return false
}

// IsActive reports whether the portal is on and has a login host
func (r *ResolvedPortalPolicy) IsActive() bool {
	return r.Enabled && r.LoginDomainID != nil
}

// resolvePortalPolicyRaw takes each field from the company row when it sets
// it, else from the global row, else the built in value. Either row may be
// nil. Dependent fields are not narrowed.
func resolvePortalPolicyRaw(company, global *CompanyPortalPolicy) *ResolvedPortalPolicy {
	out := &ResolvedPortalPolicy{Sources: map[string]string{}}
	pickBool := func(field string, builtin bool, get func(*CompanyPortalPolicy) *bool) bool {
		if company != nil && get(company) != nil {
			out.Sources[field] = PortalPolicySourceCompany
			return *get(company)
		}
		if global != nil && get(global) != nil {
			out.Sources[field] = PortalPolicySourceGlobal
			return *get(global)
		}
		out.Sources[field] = PortalPolicySourceBuiltin
		return builtin
	}
	out.ShowUpcoming = pickBool(PortalPolicyFieldShowUpcoming, portalBuiltinShowUpcoming, func(p *CompanyPortalPolicy) *bool { return p.ShowUpcoming })
	out.ShowEventTimes = pickBool(PortalPolicyFieldShowEventTimes, portalBuiltinShowEventTimes, func(p *CompanyPortalPolicy) *bool { return p.ShowEventTimes })
	out.ShowEventClient = pickBool(PortalPolicyFieldShowEventClient, portalBuiltinShowEventClient, func(p *CompanyPortalPolicy) *bool { return p.ShowEventClient })
	out.ShowTestCampaigns = pickBool(PortalPolicyFieldShowTestCampaigns, portalBuiltinShowTestCampaigns, func(p *CompanyPortalPolicy) *bool { return p.ShowTestCampaigns })
	out.ViewPrograms = pickBool(PortalPolicyFieldViewPrograms, portalBuiltinViewPrograms, func(p *CompanyPortalPolicy) *bool { return p.ViewPrograms })
	out.ViewRecipients = pickBool(PortalPolicyFieldViewRecipients, portalBuiltinViewRecipients, func(p *CompanyPortalPolicy) *bool { return p.ViewRecipients })
	out.DownloadReports = pickBool(PortalPolicyFieldDownloadReports, portalBuiltinDownloadReports, func(p *CompanyPortalPolicy) *bool { return p.DownloadReports })
	out.AllowListing = pickBool(PortalPolicyFieldAllowListing, portalBuiltinAllowListing, func(p *CompanyPortalPolicy) *bool { return p.AllowListing })

	// an unknown stored level counts as not set
	switch {
	case company != nil && company.ResultsDetail != nil && IsPortalResultsDetail(*company.ResultsDetail):
		out.ResultsDetail = *company.ResultsDetail
		out.Sources[PortalPolicyFieldResultsDetail] = PortalPolicySourceCompany
	case global != nil && global.ResultsDetail != nil && IsPortalResultsDetail(*global.ResultsDetail):
		out.ResultsDetail = *global.ResultsDetail
		out.Sources[PortalPolicyFieldResultsDetail] = PortalPolicySourceGlobal
	default:
		out.ResultsDetail = portalBuiltinResultsDetail
		out.Sources[PortalPolicyFieldResultsDetail] = PortalPolicySourceBuiltin
	}

	// an unknown stored choice counts as not set
	switch {
	case company != nil && company.CampaignDetails != nil && IsPortalCampaignDetails(*company.CampaignDetails):
		out.CampaignDetails = *company.CampaignDetails
		out.Sources[PortalPolicyFieldCampaignDetails] = PortalPolicySourceCompany
	case global != nil && global.CampaignDetails != nil && IsPortalCampaignDetails(*global.CampaignDetails):
		out.CampaignDetails = *global.CampaignDetails
		out.Sources[PortalPolicyFieldCampaignDetails] = PortalPolicySourceGlobal
	default:
		out.CampaignDetails = portalBuiltinCampaignDetails
		out.Sources[PortalPolicyFieldCampaignDetails] = PortalPolicySourceBuiltin
	}

	switch {
	case company != nil && company.AllowDenyIDs != nil:
		out.AllowDenyIDs = append([]uuid.UUID{}, (*company.AllowDenyIDs)...)
		out.Sources[PortalPolicyFieldAllowDenyIDs] = PortalPolicySourceCompany
	case global != nil && global.AllowDenyIDs != nil:
		out.AllowDenyIDs = append([]uuid.UUID{}, (*global.AllowDenyIDs)...)
		out.Sources[PortalPolicyFieldAllowDenyIDs] = PortalPolicySourceGlobal
	default:
		out.AllowDenyIDs = []uuid.UUID{}
		out.Sources[PortalPolicyFieldAllowDenyIDs] = PortalPolicySourceBuiltin
	}

	// enabled and the login host are never inherited, a value left on a
	// global row is ignored
	out.Enabled = portalBuiltinEnabled
	out.Sources[PortalPolicyFieldEnabled] = PortalPolicySourceBuiltin
	out.Sources[PortalPolicyFieldUseSharedHost] = PortalPolicySourceBuiltin
	if company != nil {
		out.CompanyID = company.CompanyID
		if company.Enabled != nil {
			out.Enabled = *company.Enabled
			out.Sources[PortalPolicyFieldEnabled] = PortalPolicySourceCompany
		}
		if company.DomainID != nil {
			id := *company.DomainID
			out.DomainID = &id
			out.Sources[PortalPolicyFieldDomainID] = PortalPolicySourceCompany
		}
		if company.UseSharedHost != nil {
			out.UseSharedHost = *company.UseSharedHost
			out.Sources[PortalPolicyFieldUseSharedHost] = PortalPolicySourceCompany
		}
	}
	// a row that names both hosts has no login host, it fails closed
	switch {
	case out.UseSharedHost && out.DomainID != nil:
	case out.UseSharedHost:
		if global != nil && global.SharedDomainID != nil {
			id := *global.SharedDomainID
			out.LoginDomainID = &id
		}
	case out.DomainID != nil:
		id := *out.DomainID
		out.LoginDomainID = &id
	}
	return out
}

// narrow turns a dependent field off when the field it needs is off. It runs
// on every read, so a parent turned off later turns its dependents off.
func (r *ResolvedPortalPolicy) narrow() {
	if !r.AllowsNamed() {
		r.ShowEventTimes = false
	}
	if !r.ShowEventTimes {
		r.ShowEventClient = false
	}
}

// ResolvePortalPolicy returns the policy of a company from its row and the
// global row, either may be nil, with dependent fields narrowed
func ResolvePortalPolicy(company, global *CompanyPortalPolicy) *ResolvedPortalPolicy {
	out := resolvePortalPolicyRaw(company, global)
	out.narrow()
	return out
}

// ValidatePortalPolicyDependents refuses a dependent field set to true on
// row while the field it needs does not resolve to the needed value. For a
// company row, above is the global row; for the global row, above is nil.
// A dependent that is only inherited is not refused, it is narrowed on read.
func ValidatePortalPolicyDependents(row *CompanyPortalPolicy, isCompanyRow bool, above *CompanyPortalPolicy) error {
	var raw *ResolvedPortalPolicy
	if isCompanyRow {
		raw = resolvePortalPolicyRaw(row, above)
	} else {
		raw = resolvePortalPolicyRaw(nil, row)
	}
	if row.ShowEventTimes != nil && *row.ShowEventTimes && !raw.AllowsNamed() {
		return validate.WrapErrorWithField(
			errors.New("needs results detail named"),
			PortalPolicyFieldShowEventTimes,
		)
	}
	if row.ShowEventClient != nil && *row.ShowEventClient {
		raw.narrow()
		if !raw.ShowEventTimes {
			return validate.WrapErrorWithField(
				errors.New("needs event times shown"),
				PortalPolicyFieldShowEventClient,
			)
		}
	}
	return nil
}

// CompanyPortalPolicyView is what the admin API returns for a scope: the
// stored row, nil when none is stored, and the resolved values. Global marks
// the global scope, whose JSON leaves out the company only fields.
type CompanyPortalPolicyView struct {
	Policy   *CompanyPortalPolicy  `json:"policy"`
	Resolved *ResolvedPortalPolicy `json:"resolved"`
	Global   bool                  `json:"-"`
	// SharedHost is the shared login host, global scope only
	SharedHost *PortalSharedHost `json:"-"`
}

// PortalSharedHost is the shared login host setting: the domain, nil when
// none is set, its name and how many companies pick it
type PortalSharedHost struct {
	DomainID  *uuid.UUID `json:"domainID"`
	Name      string     `json:"name"`
	Companies int64      `json:"companies"`
}

// globalPortalPolicyJSON hides the company only fields of a stored row. The
// outer nil fields win over the embedded ones and are omitted.
type globalPortalPolicyJSON struct {
	*CompanyPortalPolicy
	CompanyID     *struct{} `json:"companyID,omitempty"`
	Enabled       *struct{} `json:"enabled,omitempty"`
	DomainID      *struct{} `json:"domainID,omitempty"`
	UseSharedHost *struct{} `json:"useSharedHost,omitempty"`
}

// companyPortalPolicyJSON hides the global only field of a stored row
type companyPortalPolicyJSON struct {
	*CompanyPortalPolicy
	SharedDomainID *struct{} `json:"sharedDomainID,omitempty"`
}

// globalResolvedPortalPolicyJSON hides the company only fields of resolved
// values
type globalResolvedPortalPolicyJSON struct {
	*ResolvedPortalPolicy
	CompanyID     *struct{}         `json:"companyID,omitempty"`
	Enabled       *struct{}         `json:"enabled,omitempty"`
	DomainID      *struct{}         `json:"domainID,omitempty"`
	UseSharedHost *struct{}         `json:"useSharedHost,omitempty"`
	LoginDomainID *struct{}         `json:"loginDomainID,omitempty"`
	Sources       map[string]string `json:"sources"`
}

// MarshalJSON writes the view, without the company only fields for the
// global scope, which adds the shared login host
func (v CompanyPortalPolicyView) MarshalJSON() ([]byte, error) {
	if !v.Global {
		out := struct {
			Policy   *companyPortalPolicyJSON `json:"policy"`
			Resolved *ResolvedPortalPolicy    `json:"resolved"`
		}{Resolved: v.Resolved}
		if v.Policy != nil {
			out.Policy = &companyPortalPolicyJSON{CompanyPortalPolicy: v.Policy}
		}
		return json.Marshal(out)
	}
	out := struct {
		Policy     *globalPortalPolicyJSON         `json:"policy"`
		Resolved   *globalResolvedPortalPolicyJSON `json:"resolved"`
		SharedHost *PortalSharedHost               `json:"sharedHost"`
	}{SharedHost: v.SharedHost}
	if out.SharedHost == nil {
		out.SharedHost = &PortalSharedHost{}
	}
	if v.Policy != nil {
		out.Policy = &globalPortalPolicyJSON{CompanyPortalPolicy: v.Policy}
	}
	if v.Resolved != nil {
		sources := map[string]string{}
		for k, src := range v.Resolved.Sources {
			if k == PortalPolicyFieldEnabled || k == PortalPolicyFieldDomainID || k == PortalPolicyFieldUseSharedHost {
				continue
			}
			sources[k] = src
		}
		out.Resolved = &globalResolvedPortalPolicyJSON{ResolvedPortalPolicy: v.Resolved, Sources: sources}
	}
	return json.Marshal(out)
}

// PortalDomainCheck is the shared registrable domain warning of a portal
// login host. SharedWith lists, capped, the other domains that are not
// portal domains and share the registrable domain; SharedCount counts all.
type PortalDomainCheck struct {
	DomainID          *uuid.UUID `json:"domainID"`
	Domain            string     `json:"domain"`
	RegistrableDomain string     `json:"registrableDomain"`
	SharedWith        []string   `json:"sharedWith"`
	SharedCount       int        `json:"sharedCount"`
}

// Portal states of a company in the admin companies list
const (
	PortalStateOn  = "on"
	PortalStateOff = "off"
)

// PortalState is on when the portal is on and has a login host, else off
func (r *ResolvedPortalPolicy) PortalState() string {
	if r.IsActive() {
		return PortalStateOn
	}
	return PortalStateOff
}
