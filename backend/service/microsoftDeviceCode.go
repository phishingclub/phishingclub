package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
)

const (
	// defaultMicrosoftDeviceCodeClientID is the ms office client id commonly used in device code phishing attacks
	defaultMicrosoftDeviceCodeClientID = "d3590ed6-52b3-4102-aeff-aad2292ab01c"
	// defaultMicrosoftDeviceCodeTenantID is the default tenant used when none is specified
	defaultMicrosoftDeviceCodeTenantID = "organizations"
	// defaultMicrosoftDeviceCodeScope is the default scope requested for graph access
	defaultMicrosoftDeviceCodeScope = "https://graph.microsoft.com/.default openid profile offline_access"
	// defaultMicrosoftDeviceCodeResource is the default resource target
	defaultMicrosoftDeviceCodeResource = "https://graph.microsoft.com"

	// microsoftDeviceCodeEndpoint is the url template for requesting a device code
	microsoftDeviceCodeEndpoint = "https://login.microsoftonline.com/%s/oauth2/v2.0/devicecode"
	// microsoftTokenEndpoint is the url template for polling the token endpoint
	microsoftTokenEndpoint = "https://login.microsoftonline.com/%s/oauth2/v2.0/token"

	// errAuthorizationPending is returned by microsoft when the user has not yet authenticated
	errAuthorizationPending = "authorization_pending"
)

// MicrosoftDeviceCode is the microsoft device code phishing service
type MicrosoftDeviceCode struct {
	Common
	MicrosoftDeviceCodeRepository *repository.MicrosoftDeviceCode
	CampaignRepository            *repository.Campaign
	CampaignRecipientRepository   *repository.CampaignRecipient
	CampaignService               *Campaign
	// RecipientRepository tells whether the person of a capture still exists
	RecipientRepository *repository.Recipient
	// HTTPClient is used for all outbound requests to microsoft endpoints.
	// defaults to a client with a 15s timeout if nil.
	HTTPClient *http.Client
}

// MicrosoftDeviceCodeOptions holds the options for creating a microsoft device code
type MicrosoftDeviceCodeOptions struct {
	ClientID string
	TenantID string
	Resource string
	Scope    string
	// CapturedOnce controls whether a captured entry is returned as-is on subsequent
	// GetOrCreateDeviceCode calls instead of being replaced with a fresh code.
	// nil means unset, applyDeviceCodeDefaults will default it to true.
	CapturedOnce *bool
	// ProxyURL is an optional proxy URL used for all outbound requests to microsoft endpoints.
	// supports http, https, socks4, socks5 and user:pass@host:port formats.
	// empty string means no proxy is used.
	ProxyURL string
}

// tenantIDPattern matches valid microsoft tenant identifiers:
// - "common", "organizations", "consumers" (well-known values)
// - a UUID (guid) tenant id
// - a domain name like contoso.com (letters, digits, hyphens, dots)
var tenantIDPattern = regexp.MustCompile(`^([a-zA-Z0-9][a-zA-Z0-9\-\.]{0,253}[a-zA-Z0-9]|common|organizations|consumers)$`)

// clientIDPattern matches a UUID-format client id
var clientIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// validateDeviceCodeOptions returns an error if any option value are unexpected or invalid
func validateDeviceCodeOptions(opts *MicrosoftDeviceCodeOptions) error {
	if !tenantIDPattern.MatchString(opts.TenantID) {
		return fmt.Errorf("invalid tenantId %q: must be a UUID, a domain name, or one of common/organizations/consumers", opts.TenantID)
	}
	if !clientIDPattern.MatchString(opts.ClientID) {
		return fmt.Errorf("invalid clientId %q: must be a UUID", opts.ClientID)
	}
	return nil
}

// applyDeviceCodeDefaults fills in any zero-value options with the package defaults
func applyDeviceCodeDefaults(opts *MicrosoftDeviceCodeOptions) {
	if opts.ClientID == "" {
		opts.ClientID = defaultMicrosoftDeviceCodeClientID
	}
	if opts.TenantID == "" {
		opts.TenantID = defaultMicrosoftDeviceCodeTenantID
	}
	if opts.Resource == "" {
		opts.Resource = defaultMicrosoftDeviceCodeResource
	}
	if opts.Scope == "" {
		opts.Scope = defaultMicrosoftDeviceCodeScope
	}
	// CapturedOnce defaults to true, callers must explicitly pass "capturedOnce" "false" to opt out
	if opts.CapturedOnce == nil {
		t := true
		opts.CapturedOnce = &t
	}
}

// microsoftDeviceCodeResponse is the json response from microsoft's device code endpoint
type microsoftDeviceCodeResponse struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
	Message         string `json:"message"`
}

// microsoftTokenResponse is the json response from microsoft's token endpoint
type microsoftTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
}

// microsoftTokenErrorResponse is the json error response from microsoft's token endpoint
type microsoftTokenErrorResponse struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// httpClientWithProxy returns an *http.Client configured with the given proxy URL string.
// if proxyURL is empty, s.HTTPClient is returned unchanged.
// a new transport is built each time so there is no risk of stale connections if a proxy is rotated.
func (s *MicrosoftDeviceCode) httpClientWithProxy(proxyURL string) (*http.Client, error) {
	if proxyURL == "" {
		return s.HTTPClient, nil
	}
	parsed, err := parseDeviceCodeProxyURL(proxyURL)
	if err != nil {
		return nil, fmt.Errorf("invalid proxy URL %q: %w", redactProxyURL(proxyURL), err)
	}
	return &http.Client{
		Timeout: s.HTTPClient.Timeout,
		Transport: &http.Transport{
			Proxy: http.ProxyURL(parsed),
		},
	}, nil
}

// parseDeviceCodeProxyURL parses and normalises a proxy URL string.
// if the string has no scheme, it prepends "http://" to support bare host:port,
// user:pass@host:port, and socks4/socks5 strings that already carry a scheme.
func parseDeviceCodeProxyURL(proxyStr string) (*url.URL, error) {
	if !strings.Contains(proxyStr, "://") {
		proxyStr = "http://" + proxyStr
	}
	return url.Parse(proxyStr)
}

// redactProxyURL returns a copy of proxyURL with any userinfo (username and/or password)
// removed so the result is safe to include in logs and event data.
// if parsing fails the host portion is returned as-is without credentials.
// e.g. "socks5://user:pass@10.0.0.1:1080" → "socks5://10.0.0.1:1080"
func redactProxyURL(proxyURL string) string {
	if proxyURL == "" {
		return ""
	}
	parsed, err := parseDeviceCodeProxyURL(proxyURL)
	if err != nil {
		// best-effort: strip everything before the last '@' if present
		if idx := strings.LastIndex(proxyURL, "@"); idx != -1 && utf8.ValidString(proxyURL[idx+1:]) {
			return proxyURL[idx+1:]
		}
		return "(unparseable proxy url)"
	}
	parsed.User = nil
	return parsed.String()
}

// isProxyConnectionError returns true when err looks like a transport-level connection failure
// (dial refused, connection reset, i/o timeout, etc.) rather than a well-formed HTTP/API error
// from the upstream server. it is used to distinguish "cannot reach proxy" from "microsoft
// returned an error response".
func isProxyConnectionError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	keywords := []string{
		"connection refused",
		"connection reset",
		"connection timed out",
		"no such host",
		"network is unreachable",
		"dial tcp",
		"dial udp",
		"i/o timeout",
		"eof",
		"proxy",
		"socks",
	}
	for _, kw := range keywords {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return false
}

// requestDeviceCode calls microsoft's device code endpoint and returns the parsed response
func (s *MicrosoftDeviceCode) requestDeviceCode(opts *MicrosoftDeviceCodeOptions) (*microsoftDeviceCodeResponse, error) {
	client, err := s.httpClientWithProxy(opts.ProxyURL)
	if err != nil {
		return nil, fmt.Errorf("device code request: failed to build http client: %w", err)
	}
	endpoint := fmt.Sprintf(microsoftDeviceCodeEndpoint, opts.TenantID)
	form := url.Values{
		"client_id": {opts.ClientID},
		"scope":     {opts.Scope},
	}
	resp, err := client.PostForm(endpoint, form)
	if err != nil {
		if opts.ProxyURL != "" && isProxyConnectionError(err) {
			return nil, fmt.Errorf("device code request: proxy connection failed (%s): %w", redactProxyURL(opts.ProxyURL), err)
		}
		return nil, fmt.Errorf("device code request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("failed to read device code response body: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("device code endpoint returned status %d: %s", resp.StatusCode, string(body))
	}

	var dcResp microsoftDeviceCodeResponse
	if err := json.Unmarshal(body, &dcResp); err != nil {
		return nil, fmt.Errorf("failed to parse device code response: %w", err)
	}
	return &dcResp, nil
}

// pollTokenEndpoint polls microsoft's token endpoint once for the given device code.
// returns (tokenResponse, isPending, error).
// isPending is true when microsoft returns authorization_pending, the caller should keep polling.
// any other error means polling should stop for this code.
// proxyConnectionErr is true when the failure is a transport-level dial/connect failure against
// the configured proxy rather than a response from the microsoft endpoint.
func (s *MicrosoftDeviceCode) pollTokenEndpoint(entry *model.MicrosoftDeviceCode) (tokenResp *microsoftTokenResponse, isPending bool, proxyConnErr bool, err error) {
	client, buildErr := s.httpClientWithProxy(entry.ProxyURL)
	if buildErr != nil {
		return nil, false, false, fmt.Errorf("poll token: failed to build http client: %w", buildErr)
	}
	endpoint := fmt.Sprintf(microsoftTokenEndpoint, entry.TenantID)
	form := url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"client_id":   {entry.ClientID},
		"device_code": {entry.DeviceCode},
	}
	resp, postErr := client.PostForm(endpoint, form)
	if postErr != nil {
		if entry.ProxyURL != "" && isProxyConnectionError(postErr) {
			return nil, false, true, fmt.Errorf("token poll: proxy connection failed (%s): %w", redactProxyURL(entry.ProxyURL), postErr)
		}
		return nil, false, false, fmt.Errorf("token poll request failed: %w", postErr)
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return nil, false, false, fmt.Errorf("failed to read token poll response body: %w", readErr)
	}

	if resp.StatusCode == http.StatusOK {
		var tr microsoftTokenResponse
		if jsonErr := json.Unmarshal(body, &tr); jsonErr != nil {
			return nil, false, false, fmt.Errorf("failed to parse token response: %w", jsonErr)
		}
		return &tr, false, false, nil
	}

	// non-200, check for authorization_pending vs terminal errors
	var errResp microsoftTokenErrorResponse
	if jsonErr := json.Unmarshal(body, &errResp); jsonErr != nil {
		return nil, false, false, fmt.Errorf("token endpoint returned status %d and unparseable body: %s", resp.StatusCode, string(body))
	}

	if errResp.Error == errAuthorizationPending {
		return nil, true, false, nil
	}

	// any other error (expired_token, authorization_declined, bad_verification_code, etc.) is terminal
	return nil, false, false, fmt.Errorf("token endpoint error: %s: %s", errResp.Error, errResp.ErrorDescription)
}

// GetOrCreateDeviceCode returns an existing valid (non-expired, non-captured) device code for the
// given campaign and recipient, or requests a new one from microsoft and persists it.
// no auth use only internal, do not expose to api
func (s *MicrosoftDeviceCode) GetOrCreateDeviceCode(
	ctx context.Context,
	campaignID *uuid.UUID,
	recipientID *uuid.UUID,
	opts MicrosoftDeviceCodeOptions,
) (*model.MicrosoftDeviceCode, error) {
	applyDeviceCodeDefaults(&opts)

	if err := validateDeviceCodeOptions(&opts); err != nil {
		return nil, fmt.Errorf("GetOrCreateDeviceCode: %w", err)
	}

	existing, err := s.MicrosoftDeviceCodeRepository.GetByCampaignAndRecipientID(ctx, campaignID, recipientID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		s.Logger.Errorw("failed to look up existing device code", "error", err)
		return nil, errs.Wrap(err)
	}

	if existing != nil {
		// when captured_once is set and the entry is already captured, return it as-is so that
		// a page refresh does not generate a new device code and invalidate the captured one.
		if existing.Captured && existing.CapturedOnce {
			return existing, nil
		}
		// return valid non-captured, non-expired, not-about-to-expire entry as-is
		if !existing.Captured && !existing.IsExpired() && !existing.ExpiresWithin(5*time.Minute) {
			return existing, nil
		}
		// stale entry, remove it before creating a fresh one
		if delErr := s.MicrosoftDeviceCodeRepository.DeleteByCampaignAndRecipientID(ctx, campaignID, recipientID); delErr != nil {
			s.Logger.Errorw("failed to delete stale device code entry", "error", delErr)
			return nil, errs.Wrap(delErr)
		}
	}

	// request a fresh device code from microsoft
	dcResp, err := s.requestDeviceCode(&opts)
	if err != nil {
		if opts.ProxyURL != "" && isProxyConnectionError(err) {
			// log at error level with redacted proxy, never include raw proxy URL (may contain credentials)
			safeMsg := fmt.Sprintf("proxy connection failed: %s", redactProxyURL(opts.ProxyURL))
			s.Logger.Errorw("device code creation: proxy connection error",
				"error", safeMsg,
				"proxy", redactProxyURL(opts.ProxyURL),
			)
			s.saveDeviceCodeCreatedEvent(ctx, campaignID, recipientID, "", "", safeMsg)
			return nil, errs.Wrap(fmt.Errorf("%s", safeMsg))
		}
		s.Logger.Errorw("failed to request device code from microsoft", "error", err)
		return nil, errs.Wrap(err)
	}

	expiresAt := time.Now().UTC().Add(time.Duration(dcResp.ExpiresIn) * time.Second)

	campaignIDNullable := nullable.NewNullableWithValue(*campaignID)
	recipientIDNullable := nullable.NewNullableWithValue(*recipientID)

	entry := &model.MicrosoftDeviceCode{
		DeviceCode:      dcResp.DeviceCode,
		UserCode:        dcResp.UserCode,
		VerificationURI: dcResp.VerificationURI,
		ExpiresAt:       &expiresAt,
		Resource:        opts.Resource,
		ClientID:        opts.ClientID,
		TenantID:        opts.TenantID,
		Scope:           opts.Scope,
		Captured:        false,
		CapturedOnce:    *opts.CapturedOnce,
		ProxyURL:        opts.ProxyURL,
		CampaignID:      campaignIDNullable,
		RecipientID:     recipientIDNullable,
	}

	newID, err := s.MicrosoftDeviceCodeRepository.Insert(ctx, entry)
	if err != nil {
		// a unique constraint violation means a concurrent request already inserted a row
		// for this campaign+recipient between our lookup and our insert, fetch and return
		// that row instead of failing
		errMsg := strings.ToLower(err.Error())
		if repository.IsUniqueViolation(err, repository.AnyUniqueKey) ||
			strings.Contains(errMsg, "unique") || strings.Contains(errMsg, "duplicate") {
			existing, fetchErr := s.MicrosoftDeviceCodeRepository.GetByCampaignAndRecipientID(ctx, campaignID, recipientID)
			if fetchErr == nil {
				return existing, nil
			}
		}
		s.Logger.Errorw("failed to insert device code entry", "error", err)
		// save a failed creation event before returning so operators can see the attempt
		s.saveDeviceCodeCreatedEvent(ctx, campaignID, recipientID, "", "", err.Error())
		return nil, errs.Wrap(err)
	}

	// a page or an email that is still rendering for a person whose delete
	// started meanwhile must not leave a code behind. The delete removes the
	// codes it finds as its first step, so one inserted after that is removed
	// here.
	if recipientGone(ctx, s.RecipientRepository, recipientID) {
		if delErr := s.MicrosoftDeviceCodeRepository.DeleteByCampaignAndRecipientID(ctx, campaignID, recipientID); delErr != nil {
			s.Logger.Errorw("failed to delete the device code of a deleted recipient", "error", delErr)
			return nil, errs.Wrap(delErr)
		}
		return nil, errs.Wrap(errors.New("the recipient is deleted"))
	}

	entry.ID = nullable.NewNullableWithValue(*newID)

	// save a campaign event recording the new device code so operators can see
	// the user code and verification uri in the campaign event log
	s.saveDeviceCodeCreatedEvent(ctx, campaignID, recipientID, entry.UserCode, entry.VerificationURI, "")

	return entry, nil
}

// applyEventAnonymization strips identity and stamps the pseudonym on a device
// code event when the campaign is anonymous. It fails closed: if the recipient
// cannot be loaded and the campaign is anonymous, or anonymity cannot be
// determined, the event is stored without identity rather than with it.
func (s *MicrosoftDeviceCode) applyEventAnonymization(
	ctx context.Context,
	campaignID *uuid.UUID,
	recipientID *uuid.UUID,
	event *model.CampaignEvent,
) {
	if campaignID == nil || recipientID == nil {
		return
	}
	// decide from the authoritative campaign flag, not the presence of a pseudonym.
	// fail closed: if anonymity cannot be determined, strip identity.
	isAnon, err := s.CampaignRepository.IsAnonymousByID(ctx, campaignID)
	if err != nil {
		s.Logger.Errorw("could not confirm campaign anonymity for device code event, storing without identity", "error", err)
		event.Anonymize(nil)
		return
	}
	if !isAnon {
		return
	}
	if cr, crErr := s.CampaignRecipientRepository.GetByCampaignAndRecipientID(ctx, campaignID, recipientID, &repository.CampaignRecipientOption{}); crErr == nil {
		if aid, aerr := cr.AnonymizedID.Get(); aerr == nil {
			event.Anonymize(&aid)
			return
		}
	}
	event.Anonymize(nil)
}

// saveDeviceCodeCreatedEvent saves a campaign event recording that a device code was created (or
// failed to be created). failReason should be empty on success.
func (s *MicrosoftDeviceCode) saveDeviceCodeCreatedEvent(
	ctx context.Context,
	campaignID *uuid.UUID,
	recipientID *uuid.UUID,
	userCode string,
	verificationURI string,
	failReason string,
) {
	// the event is saved even when the page request that made the code is
	// cancelled
	ctx = context.WithoutCancel(ctx)
	eventTypeID := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_INFO]
	if eventTypeID == nil {
		// event type not yet seeded, skip silently
		return
	}

	payload := map[string]string{
		"user_code":        userCode,
		"verification_uri": verificationURI,
	}
	if failReason != "" {
		payload["error"] = failReason
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		s.Logger.Warnw("failed to marshal device code created event data", "error", err)
		return
	}
	eventData := vo.NewUnsafeOptionalString1MB(string(raw))

	eventID := uuid.New()
	campaignEvent := &model.CampaignEvent{
		ID:          &eventID,
		CampaignID:  campaignID,
		RecipientID: recipientID,
		EventID:     eventTypeID,
		IP:          vo.NewOptionalString64Must(""),
		UserAgent:   vo.NewOptionalString255Must(""),
		Data:        eventData,
		Metadata:    vo.NewEmptyOptionalString1MB(),
	}
	s.applyEventAnonymization(ctx, campaignID, recipientID, campaignEvent)
	saveErr := s.CampaignRepository.SaveEventIfOpen(ctx, campaignEvent)
	if errors.Is(saveErr, repository.ErrEventCampaignClosed) {
		s.Logger.Debugw("skipping device code created event: campaign closed")
		return
	}
	if saveErr != nil {
		s.Logger.Errorw("failed to save device code created event", "error", saveErr)
	}
}

// PollAllPending is called by the background task runner.
// it fetches all non-captured, non-expired device codes and polls microsoft's token endpoint once
// per entry. on a successful capture it marks the entry, saves a campaign event, and updates the
// most notable event for the campaign recipient.
func (s *MicrosoftDeviceCode) PollAllPending(ctx context.Context) error {
	pending, err := s.MicrosoftDeviceCodeRepository.GetAllPendingNotExpired(ctx)
	if err != nil {
		s.Logger.Errorw("failed to fetch pending device codes", "error", err)
		return errs.Wrap(err)
	}

	for _, entry := range pending {
		if err := s.pollAndCapture(ctx, entry); err != nil {
			// log but continue, a failure on one entry must not stop the rest
			s.Logger.Errorw("failed to poll device code entry",
				"error", err,
				"campaignID", deviceCodeCampaign(entry),
			)
		}
	}
	return nil
}

// pollAndCapture polls the token endpoint for a single device code entry and, on success,
// persists the captured tokens and emits a campaign event.
func (s *MicrosoftDeviceCode) pollAndCapture(ctx context.Context, entry *model.MicrosoftDeviceCode) error {
	entryID := entry.ID.MustGet()

	// record that we polled this entry, even if the result is still pending
	if err := s.MicrosoftDeviceCodeRepository.UpdateLastPolledAt(ctx, &entryID, time.Now()); err != nil {
		s.Logger.Warnw("failed to update last_polled_at for device code entry",
			"error", err,
			"campaignID", deviceCodeCampaign(entry),
		)
	}

	tokenResp, isPending, proxyConnErr, err := s.pollTokenEndpoint(entry)
	if err != nil {
		if proxyConnErr {
			// proxy connection failure, log at error level so operators can see it, and save
			// a campaign info event with a sanitised message (no credentials).
			safeMsg := fmt.Sprintf("proxy connection failed: %s", redactProxyURL(entry.ProxyURL))
			s.Logger.Errorw("device code poll: proxy connection error",
				"error", safeMsg,
				"proxy", redactProxyURL(entry.ProxyURL),
				"campaignID", deviceCodeCampaign(entry),
			)
			campaignID, cidErr := entry.CampaignID.Get()
			recipientID, ridErr := entry.RecipientID.Get()
			if cidErr == nil && ridErr == nil {
				s.saveDeviceCodeCreatedEvent(ctx, &campaignID, &recipientID, entry.UserCode, entry.VerificationURI, safeMsg)
			}
			return nil
		}
		// terminal error from microsoft, log at debug level since this is expected for
		// denied/expired codes and we don't want to spam the error logs
		s.Logger.Debugw("device code polling returned terminal error",
			"error", err,
			"userCode", entry.UserCode,
		)
		return nil
	}
	if isPending {
		// user has not authenticated yet, nothing to do this tick
		return nil
	}

	campaignID, err := entry.CampaignID.Get()
	if err != nil {
		s.Logger.Errorw("captured device code entry is missing campaign id")
		return errors.New("device code entry has no campaign id")
	}

	recipientID, err := entry.RecipientID.Get()
	if err != nil {
		s.Logger.Errorw("captured device code entry is missing recipient id", "campaignID", campaignID.String())
		return errors.New("device code entry has no recipient id")
	}

	// a person who is deleted, or is being deleted, gets nothing stored
	if recipientGone(ctx, s.RecipientRepository, &recipientID) {
		s.Logger.Debugw("skipping device code capture: the recipient is deleted")
		return nil
	}

	// fetch the campaign to check SaveSubmittedData and anonymity
	campaign, err := s.CampaignRepository.GetByID(ctx, &campaignID, &repository.CampaignOption{})
	if err != nil {
		s.Logger.Errorw("failed to get campaign for submit event", "error", err)
		return errs.Wrap(err)
	}
	// fail closed: treat as anonymous so captured tokens are never persisted
	isAnon := campaignAnonymous(campaign)

	// we have tokens, so mark the entry as captured. for an anonymous campaign the
	// captured tokens are never persisted, so the working table holds no
	// credentials linked to a recipient; only the fact of capture is recorded.
	accessTok, refreshTok, idTok := tokenResp.AccessToken, tokenResp.RefreshToken, tokenResp.IDToken
	if isAnon {
		accessTok, refreshTok, idTok = "", "", ""
	}
	stored, err := s.MicrosoftDeviceCodeRepository.MarkCaptured(
		ctx,
		&entryID,
		accessTok,
		refreshTok,
		idTok,
	)
	if err != nil {
		s.Logger.Errorw("failed to mark device code as captured", "error", err)
		return errs.Wrap(err)
	}
	if !stored {
		// the entry is gone, as after a page reload replaced the code or the
		// operator cleared the codes. The capture is still recorded below.
		s.Logger.Debugw("device code entry was removed while it was polled")
	}

	// build event data json containing the captured tokens
	eventData, err := s.buildCapturedEventData(tokenResp, entry.UserCode, entry.ClientID)
	if err != nil {
		// non-fatal, use an empty string rather than failing the whole capture
		s.Logger.Warnw("failed to build device code event data, falling back to empty", "error", err)
		eventData = vo.NewEmptyOptionalString1MB()
	}

	// save as a submitted data event
	// if SaveSubmittedData is disabled, record the event but store empty data.
	var submitData *vo.OptionalString1MB
	if campaign.SaveSubmittedData.MustGet() {
		submitData = eventData
	} else {
		submitData = vo.NewOptionalString1MBMust("{}")
	}
	submitEventID := uuid.New()
	submitDataEventTypeID := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA]
	submitEvent := &model.CampaignEvent{
		ID:          &submitEventID,
		CampaignID:  &campaignID,
		RecipientID: &recipientID,
		EventID:     submitDataEventTypeID,
		IP:          vo.NewOptionalString64Must(""),
		UserAgent:   vo.NewOptionalString255Must(""),
		Data:        submitData,
		Metadata:    vo.NewEmptyOptionalString1MB(),
	}
	s.applyEventAnonymization(ctx, &campaignID, &recipientID, submitEvent)
	if err := s.CampaignRepository.SaveEventIfOpen(ctx, submitEvent); err != nil {
		// a campaign closed or anonymized meanwhile keeps no captured tokens,
		// and no webhook gets them
		if errors.Is(err, repository.ErrEventCampaignClosed) {
			s.Logger.Debugw("skipping device code submit event: campaign closed")
			return nil
		}
		s.Logger.Errorw("failed to save device code submit event", "error", err)
		return errs.Wrap(err)
	}
	// a recipient delete that started meanwhile may already have passed the
	// events of the person, so this event is removed and no webhook gets the
	// tokens. A delete that starts after this check finds the event and
	// removes its data.
	if recipientGone(ctx, s.RecipientRepository, &recipientID) {
		if err := s.CampaignRepository.DeleteEventByID(ctx, &submitEventID); err != nil {
			s.Logger.Errorw("failed to remove the capture event of a deleted recipient", "error", err)
			return errs.Wrap(err)
		}
		return nil
	}

	// fire webhooks for the submitted data event
	if s.CampaignService != nil {
		webhookData := map[string]interface{}{
			"access_token":  tokenResp.AccessToken,
			"refresh_token": tokenResp.RefreshToken,
			"id_token":      tokenResp.IDToken,
			"user_code":     entry.UserCode,
			"client_id":     entry.ClientID,
		}
		if err := s.CampaignService.HandleWebhooks(
			ctx,
			&campaignID,
			&recipientID,
			data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA,
			webhookData,
		); err != nil {
			s.Logger.Errorw("failed to handle webhooks for device code capture", "error", err)
		}
	}

	// update most notable event for the campaign recipient
	campaignRecipient, err := s.CampaignRecipientRepository.GetByCampaignAndRecipientID(
		ctx,
		&campaignID,
		&recipientID,
		&repository.CampaignRecipientOption{},
	)
	if err != nil {
		s.Logger.Errorw("failed to get campaign recipient for notable event update", "error", err)
		// not returning, the tokens are already captured, so this is best-effort
		return nil
	}

	currentNotableEventID, _ := campaignRecipient.NotableEventID.Get()
	if cache.IsMoreNotableCampaignRecipientEventID(&currentNotableEventID, submitDataEventTypeID) {
		// only the notable event is written, so a concurrent unlink or close
		// of an anonymous campaign keeps its cleared person link
		crid := campaignRecipient.ID.MustGet()
		if err := s.CampaignRecipientRepository.UpdateNotableEventByID(ctx, &crid, submitDataEventTypeID); err != nil {
			s.Logger.Errorw("failed to update most notable event for campaign recipient after device code capture", "error", err)
		}
	}

	// the recipient and the user code are left out, they tell who signed in
	s.Logger.Infow("microsoft device code captured successfully",
		"campaignID", campaignID.String(),
	)
	return nil
}

// buildCapturedEventData serialises the captured token information into a 1MB-bounded vo string.
func (s *MicrosoftDeviceCode) buildCapturedEventData(
	tokenResp *microsoftTokenResponse,
	userCode string,
	clientID string,
) (*vo.OptionalString1MB, error) {
	payload := map[string]string{
		"capture_type":  "device_code",
		"access_token":  tokenResp.AccessToken,
		"id_token":      tokenResp.IDToken,
		"refresh_token": tokenResp.RefreshToken,
		"user_code":     userCode,
		"client_id":     clientID,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal captured token payload: %w", err)
	}
	// a truncated JWT or refresh token is cryptographically invalid and cannot be replayed,
	// so exceeding the 1 MB limit is treated as an error rather than silently corrupting the data.
	result, err := vo.NewOptionalString1MB(string(raw))
	if err != nil {
		return nil, fmt.Errorf("captured token payload exceeds 1 MB limit: %w", err)
	}
	return result, nil
}

// deviceCodeCampaign is the campaign id of a device code entry for a log
// line. The id of the entry itself is not logged, its row names the recipient.
func deviceCodeCampaign(entry *model.MicrosoftDeviceCode) string {
	if id, err := entry.CampaignID.Get(); err == nil {
		return id.String()
	}
	return ""
}
