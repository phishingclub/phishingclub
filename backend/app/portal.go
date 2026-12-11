package app

import (
	"context"
	"io/fs"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/api"
	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/controller"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/frontend"
	"github.com/phishingclub/phishingclub/middleware"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/service"
	"go.uber.org/zap"
)

// portal API routes
const (
	ROUTE_PORTAL_V1                        = "/api/portal/v1"
	ROUTE_PORTAL_LOGIN                     = "/login"
	ROUTE_PORTAL_LOGIN_TOTP                = "/login/totp"
	ROUTE_PORTAL_LOGIN_TOTP_SETUP          = "/login/totp-setup"
	ROUTE_PORTAL_LOGIN_RENEW               = "/login/password-renew"
	ROUTE_PORTAL_LOGIN_CANCEL              = "/login/cancel"
	ROUTE_PORTAL_LOGIN_MFA                 = "/login/mfa"
	ROUTE_PORTAL_LOGIN_PASSKEY             = "/login/passkey"
	ROUTE_PORTAL_LOGIN_PASSKEY_BEGIN       = "/login/passkey/begin"
	ROUTE_PORTAL_LOGIN_PASSKEY_SETUP       = "/login/passkey-setup"
	ROUTE_PORTAL_LOGIN_PASSKEY_SETUP_BEGIN = "/login/passkey-setup/begin"
	ROUTE_PORTAL_ACCOUNT_PASSKEYS          = "/account/passkeys"
	ROUTE_PORTAL_ACCOUNT_PASSKEYS_BEGIN    = "/account/passkeys/begin"
	ROUTE_PORTAL_ACCOUNT_PASSKEY_REMOVE    = "/account/passkeys/:id/remove"
	ROUTE_PORTAL_LOGOUT                    = "/logout"
	ROUTE_PORTAL_SESSION                   = "/session"
	ROUTE_PORTAL_SESSION_STATE             = "/session/state"
	ROUTE_PORTAL_ACCOUNT_PASSWORD          = "/account/password"
	ROUTE_PORTAL_ACCOUNT_SESSIONS          = "/account/sessions"
	ROUTE_PORTAL_ACCOUNT_SESSION_ID        = "/account/sessions/:id"
	ROUTE_PORTAL_BRANDING                  = "/branding"
	ROUTE_PORTAL_BRANDING_IMAGE            = "/branding/image/:slot"
	ROUTE_PORTAL_SSO_LOGIN                 = "/sso/login"
	ROUTE_PORTAL_SSO_CALLBACK              = "/sso/callback/:companyID"
	ROUTE_PORTAL_SSO_DISCOVER              = "/sso/discover"
)

// portal read API routes
const (
	ROUTE_PORTAL_DASHBOARD                  = "/dashboard"
	ROUTE_PORTAL_CAMPAIGNS                  = "/campaigns"
	ROUTE_PORTAL_CAMPAIGN_ID                = "/campaigns/:id"
	ROUTE_PORTAL_CAMPAIGN_GROUPS            = "/campaigns/:id/groups"
	ROUTE_PORTAL_CAMPAIGN_RECIPIENTS        = "/campaigns/:id/recipients"
	ROUTE_PORTAL_CAMPAIGN_TIMELINE          = "/campaigns/:id/timeline"
	ROUTE_PORTAL_CAMPAIGN_REPORT            = "/campaigns/:id/report.pdf"
	ROUTE_PORTAL_CAMPAIGN_DETAILS           = "/campaigns/:id/details"
	ROUTE_PORTAL_CAMPAIGN_ALLOW_LISTING     = "/campaigns/:id/allow-listing"
	ROUTE_PORTAL_PROGRAM_ALLOW_LISTING      = "/programs/:id/allow-listing"
	ROUTE_PORTAL_CAMPAIGN_PREVIEW           = "/campaigns/:id/details/:key"
	ROUTE_PORTAL_PROGRAMS                   = "/programs"
	ROUTE_PORTAL_PROGRAM_ID                 = "/programs/:id"
	ROUTE_PORTAL_PROGRAM_TIMELINE           = "/programs/:id/timeline"
	ROUTE_PORTAL_PROGRAM_GROUPS             = "/programs/:id/groups"
	ROUTE_PORTAL_PROGRAM_RECIPIENTS         = "/programs/:id/recipients"
	ROUTE_PORTAL_PROGRAM_RECIPIENT_SCHEDULE = "/programs/:id/recipients/:recipientID/schedule"
	ROUTE_PORTAL_PROGRAM_REPORT             = "/programs/:id/report.pdf"
	ROUTE_PORTAL_RECIPIENTS                 = "/recipients"
	ROUTE_PORTAL_RECIPIENT_ID               = "/recipients/:id"
	ROUTE_PORTAL_RECIPIENT_HISTORY          = "/recipients/:id/history"
	ROUTE_PORTAL_GROUPS                     = "/groups"
	ROUTE_PORTAL_GROUP_ID                   = "/groups/:id"
	ROUTE_PORTAL_GROUP_RECIPIENTS           = "/groups/:id/recipients"
)

// largest request body the portal API reads
const portalMaxBody = 64 << 10

// hostOnly returns the lowercase host part of a request host
func hostOnly(host string) (string, error) {
	host = strings.ToLower(host)
	if strings.Contains(host, ":") {
		h, _, err := net.SplitHostPort(host)
		if err != nil {
			return "", errs.Wrap(err)
		}
		return h, nil
	}
	return host, nil
}

// PortalDispatch sends requests for a portal login host to the portal
// engine and every other request to the phishing engine. The set of hosts
// is swapped whole, so a request sees the old or the new set, never a mix.
type PortalDispatch struct {
	hosts  atomic.Pointer[map[string]service.PortalHost]
	reload sync.Mutex
	portal http.Handler
	load   func(ctx context.Context) (map[string]service.PortalHost, error)
	logger *zap.SugaredLogger
	// guarded by reload
	failed   bool
	loadedAt time.Time
	// retryEvery is how often Run checks, and retries after a failed load.
	// reloadEvery is how often Run loads again after a good load, in case a
	// change event was missed.
	retryEvery  time.Duration
	reloadEvery time.Duration
	// visitor builds what the portal network filters match a request on,
	// network checks them, see SetNetworkCheck
	visitor func(r *http.Request) model.FilterVisitor
	network PortalNetworkCheck
}

// PortalNetworkCheck checks the portal network filters of a company, see
// service.PortalAuth
type PortalNetworkCheck interface {
	HostNetworkAllows(ctx context.Context, companyID uuid.UUID) bool
	EndBlockedSession(ctx context.Context, host service.PortalHost, token string, ip string)
}

// SetNetworkCheck makes the dispatch check the network filters of the
// company of an own login host on every request. visitor builds what the
// filters match a request on. Call it before the handler serves.
func (d *PortalDispatch) SetNetworkCheck(visitor func(r *http.Request) model.FilterVisitor, network PortalNetworkCheck) {
	d.visitor = visitor
	d.network = network
}

// NewPortalDispatch returns a dispatch with no hosts. load builds the set,
// see service.PortalAuth.LoadHosts.
func NewPortalDispatch(
	portal http.Handler,
	load func(ctx context.Context) (map[string]service.PortalHost, error),
	logger *zap.SugaredLogger,
) *PortalDispatch {
	d := &PortalDispatch{
		portal:      portal,
		load:        load,
		logger:      logger,
		retryEvery:  10 * time.Second,
		reloadEvery: 5 * time.Minute,
	}
	empty := map[string]service.PortalHost{}
	d.hosts.Store(&empty)
	return d
}

// Reload builds the host set again. On an error the set is emptied, so no
// host is served as a portal that may no longer be one. Run retries it.
func (d *PortalDispatch) Reload(ctx context.Context) error {
	d.reload.Lock()
	defer d.reload.Unlock()
	hosts, err := d.load(ctx)
	if err != nil {
		empty := map[string]service.PortalHost{}
		d.hosts.Store(&empty)
		d.failed = true
		return err
	}
	d.hosts.Store(&hosts)
	d.failed = false
	d.loadedAt = time.Now()
	return nil
}

// due reports if Run should load the set now
func (d *PortalDispatch) due(now time.Time) bool {
	d.reload.Lock()
	defer d.reload.Unlock()
	return d.failed || now.Sub(d.loadedAt) >= d.reloadEvery
}

// Run retries a failed load every retryEvery and loads the set again every
// reloadEvery, until ctx ends
func (d *PortalDispatch) Run(ctx context.Context) {
	ticker := time.NewTicker(d.retryEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if !d.due(now) {
				continue
			}
			if err := d.Reload(ctx); err != nil && ctx.Err() == nil {
				d.logger.Warnw("failed to load the portal hosts, no portal is served until a load succeeds", "error", err)
			}
		}
	}
}

// OnChange reloads after a portal change, see service.PortalHooks
func (d *PortalDispatch) OnChange(ctx context.Context, _ service.PortalChange) {
	// a change is saved already, a reload must not stop with the request
	ctx = context.WithoutCancel(ctx)
	if err := d.Reload(ctx); err != nil {
		d.logger.Errorw("failed to reload the portal hosts, no portal is served until a load succeeds", "error", err)
	}
}

// lookup returns what a portal login host serves: the company of an own
// host, or the shared host
func (d *PortalDispatch) lookup(host string) (service.PortalHost, bool) {
	hosts := d.hosts.Load()
	if hosts == nil {
		return service.PortalHost{}, false
	}
	h, ok := (*hosts)[host]
	return h, ok
}

// Handler wraps the phishing handler. On a portal host a plain http request
// is only redirected to https; an https request goes to the portal engine
// with the host, and the company of an own host, in its context. A visitor
// the network filters of the company of an own host refuse goes to the
// phishing handler, as on a host that is no portal, and the portal session
// it holds ends.
func (d *PortalDispatch) Handler(phishing http.Handler, isHTTPS bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, err := hostOnly(r.Host)
		if err == nil && host != "" {
			if entry, ok := d.lookup(host); ok {
				// without a visitor the network filters refuse every request
				var visitor model.FilterVisitor
				visitorCtx := r.Context()
				if d.visitor != nil {
					visitor = d.visitor(r)
					visitorCtx = service.WithPortalVisitor(visitorCtx, visitor)
				}
				if !entry.Shared && d.network != nil && !d.network.HostNetworkAllows(visitorCtx, entry.CompanyID) {
					if cookie, err := r.Cookie(service.PortalCookieName); err == nil {
						d.network.EndBlockedSession(visitorCtx, service.PortalHost{
							Host:      host,
							CompanyID: entry.CompanyID,
						}, cookie.Value, visitor.IP)
					}
					phishing.ServeHTTP(w, r)
					return
				}
				if !isHTTPS {
					target := "https://" + host + r.URL.RequestURI()
					http.Redirect(w, r, target, http.StatusPermanentRedirect)
					return
				}
				ctx := service.WithPortalHost(visitorCtx, service.PortalHost{
					Host:      host,
					CompanyID: entry.CompanyID,
					Shared:    entry.Shared,
				})
				d.portal.ServeHTTP(w, r.WithContext(ctx))
				return
			}
		}
		phishing.ServeHTTP(w, r)
	})
}

// NewPortalEngine builds the gin engine of the company portal: its own
// trusted proxies, headers, origin check, rate limits and session handler,
// the portal API routes and the portal app
func NewPortalEngine(
	conf *config.Config,
	services *Services,
	logger *zap.SugaredLogger,
	production bool,
) (*gin.Engine, error) {
	r := gin.New()
	if err := middleware.UsePortalClientIP(r, conf.IPSecurity.ClientIPTrust()); err != nil {
		return nil, errs.Wrap(err)
	}
	r.Use(gin.CustomRecovery(middleware.AbortRecovery))
	if production {
		r.Use(portalAccessLog(logger))
	} else {
		r.Use(gin.LoggerWithConfig(gin.LoggerConfig{
			Formatter: func(p gin.LogFormatterParams) string {
				return "[portal] " + p.TimeStamp.Format(time.RFC3339) + " " + p.Method + " " +
					p.Request.Host + p.Path + " " + http.StatusText(p.StatusCode) + " " + p.Latency.String() + "\n"
			},
		}))
	}
	r.Use(middleware.SecurityHeaders())
	r.Use(middleware.PortalHeaders())
	r.Use(middleware.NewSubnetRateLimiterMiddleware(20, 60))
	r.Use(middleware.PortalOriginCheck())

	response := api.NewJSONResponseHandler()
	ctrl := &controller.Portal{
		Common: controller.Common{
			Response: response,
			Logger:   logger,
		},
		PortalAuthService: services.PortalAuth,
	}
	session := middleware.NewPortalSessionHandler(services.PortalAuth, response, logger)
	loginLimit := middleware.NewSubnetRateLimiterMiddleware(1, 10)

	r.GET("/robots.txt", func(c *gin.Context) {
		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte("User-agent: *\nDisallow: /\n"))
	})

	v1 := r.Group(ROUTE_PORTAL_V1, middleware.NoStore(), limitBody(portalMaxBody))
	// login steps, no session
	v1.POST(ROUTE_PORTAL_LOGIN, loginLimit, ctrl.Login)
	v1.POST(ROUTE_PORTAL_LOGIN_TOTP, loginLimit, ctrl.LoginTOTP)
	v1.GET(ROUTE_PORTAL_LOGIN_TOTP_SETUP, loginLimit, ctrl.GetTOTPSetup)
	v1.POST(ROUTE_PORTAL_LOGIN_TOTP_SETUP, loginLimit, ctrl.VerifyTOTPSetup)
	v1.POST(ROUTE_PORTAL_LOGIN_RENEW, loginLimit, ctrl.RenewPassword)
	v1.POST(ROUTE_PORTAL_LOGIN_CANCEL, loginLimit, ctrl.CancelLogin)
	v1.GET(ROUTE_PORTAL_LOGIN_MFA, loginLimit, ctrl.LoginMFA)
	v1.POST(ROUTE_PORTAL_LOGIN_PASSKEY_BEGIN, loginLimit, ctrl.BeginLoginPasskey)
	v1.POST(ROUTE_PORTAL_LOGIN_PASSKEY, loginLimit, ctrl.LoginPasskey)
	v1.POST(ROUTE_PORTAL_LOGIN_PASSKEY_SETUP_BEGIN, loginLimit, ctrl.BeginSetupPasskey)
	v1.POST(ROUTE_PORTAL_LOGIN_PASSKEY_SETUP, loginLimit, ctrl.FinishSetupPasskey)
	// SSO, browser navigations without the X-Portal header
	ssoCtrl := &controller.PortalSSO{
		Common:           ctrl.Common,
		PortalSSOService: services.PortalSSO,
	}
	ssoLimit := middleware.NewSubnetRateLimiterMiddleware(1, 10)
	v1.GET(ROUTE_PORTAL_SSO_LOGIN, ssoLimit, ssoCtrl.Login)
	v1.GET(ROUTE_PORTAL_SSO_CALLBACK, ssoLimit, ssoCtrl.Callback)
	// shared host only, tells whether an email domain signs in with SSO
	v1.POST(ROUTE_PORTAL_SSO_DISCOVER, loginLimit, ssoCtrl.Discover)
	// branding of the host company, the image is a browser load without
	// the X-Portal header
	brandingCtrl := &controller.PortalBranding{
		Common:            ctrl.Common,
		BrandingService:   services.Branding,
		PortalSSOService:  services.PortalSSO,
		PortalAuthService: services.PortalAuth,
	}
	// signed in or not, without a session check that answers 401
	v1.GET(ROUTE_PORTAL_SESSION_STATE, ctrl.SessionState)
	v1.GET(ROUTE_PORTAL_BRANDING, brandingCtrl.Get)
	v1.GET(ROUTE_PORTAL_BRANDING_IMAGE, middleware.NewSubnetRateLimiterMiddleware(10, 30), brandingCtrl.Image)
	// the session routes
	authed := v1.Group("", session)
	authed.POST(ROUTE_PORTAL_LOGOUT, ctrl.Logout)
	authed.GET(ROUTE_PORTAL_SESSION, ctrl.Session)
	authed.POST(ROUTE_PORTAL_ACCOUNT_PASSWORD, loginLimit, ctrl.ChangePassword)
	authed.GET(ROUTE_PORTAL_ACCOUNT_SESSIONS, ctrl.Sessions)
	authed.DELETE(ROUTE_PORTAL_ACCOUNT_SESSION_ID, ctrl.RevokeSession)
	authed.GET(ROUTE_PORTAL_ACCOUNT_PASSKEYS, ctrl.Passkeys)
	authed.POST(ROUTE_PORTAL_ACCOUNT_PASSKEYS_BEGIN, loginLimit, ctrl.BeginAddPasskey)
	authed.POST(ROUTE_PORTAL_ACCOUNT_PASSKEYS, loginLimit, ctrl.AddPasskey)
	authed.POST(ROUTE_PORTAL_ACCOUNT_PASSKEY_REMOVE, loginLimit, ctrl.RemovePasskey)
	addPortalReadRoutes(authed, &controller.PortalRead{
		Common:        controller.Common{Response: response, Logger: logger},
		PortalService: services.Portal,
	})

	serveSPA := portalSPAHandler(logger)
	r.NoRoute(func(c *gin.Context) {
		if strings.HasPrefix(c.Request.URL.Path, middleware.PortalAPIPrefix) {
			c.Header("Cache-Control", "no-store")
			response.NotFound(c)
			return
		}
		serveSPA(c)
	})
	r.NoMethod(func(c *gin.Context) {
		c.AbortWithStatus(http.StatusNotFound)
	})
	return r, nil
}

// addPortalReadRoutes adds the read API to the session group. The report
// downloads render in a headless browser and get the time the admin report
// routes get. The campaign previews are browser navigations without the
// X-Portal header, see middleware.PortalOriginCheck.
func addPortalReadRoutes(authed *gin.RouterGroup, read *controller.PortalRead) {
	report := middleware.ExtendedTimeout(3 * time.Minute)
	authed.GET(ROUTE_PORTAL_DASHBOARD, read.Dashboard)
	authed.GET(ROUTE_PORTAL_CAMPAIGNS, read.Campaigns)
	authed.GET(ROUTE_PORTAL_CAMPAIGN_ID, read.Campaign)
	authed.GET(ROUTE_PORTAL_CAMPAIGN_GROUPS, read.CampaignGroups)
	authed.GET(ROUTE_PORTAL_CAMPAIGN_RECIPIENTS, read.CampaignRecipients)
	authed.GET(ROUTE_PORTAL_CAMPAIGN_TIMELINE, read.CampaignTimeline)
	authed.GET(ROUTE_PORTAL_CAMPAIGN_REPORT, report, read.CampaignReport)
	authed.GET(ROUTE_PORTAL_CAMPAIGN_DETAILS, read.CampaignDetails)
	// a preview renders a template and may inline images, so it has its own
	// limit next to the engine wide one
	authed.GET(ROUTE_PORTAL_CAMPAIGN_PREVIEW, middleware.NewSubnetRateLimiterMiddleware(5, 30), read.CampaignPreview)
	authed.GET(ROUTE_PORTAL_CAMPAIGN_ALLOW_LISTING, read.CampaignAllowListing)
	authed.GET(ROUTE_PORTAL_PROGRAMS, read.Programs)
	authed.GET(ROUTE_PORTAL_PROGRAM_ID, read.Program)
	authed.GET(ROUTE_PORTAL_PROGRAM_TIMELINE, read.ProgramTimeline)
	authed.GET(ROUTE_PORTAL_PROGRAM_GROUPS, read.ProgramGroups)
	authed.GET(ROUTE_PORTAL_PROGRAM_RECIPIENTS, read.ProgramRecipients)
	authed.GET(ROUTE_PORTAL_PROGRAM_RECIPIENT_SCHEDULE, read.ProgramRecipientSchedule)
	authed.GET(ROUTE_PORTAL_PROGRAM_REPORT, report, read.ProgramReport)
	authed.GET(ROUTE_PORTAL_PROGRAM_ALLOW_LISTING, read.ProgramAllowListing)
	authed.GET(ROUTE_PORTAL_RECIPIENTS, read.Recipients)
	authed.GET(ROUTE_PORTAL_RECIPIENT_ID, read.Recipient)
	authed.GET(ROUTE_PORTAL_RECIPIENT_HISTORY, read.RecipientHistory)
	authed.GET(ROUTE_PORTAL_GROUPS, read.Groups)
	authed.GET(ROUTE_PORTAL_GROUP_ID, read.Group)
	authed.GET(ROUTE_PORTAL_GROUP_RECIPIENTS, read.GroupRecipients)
}

// limitBody caps the request body
func limitBody(n int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, n)
		}
		c.Next()
	}
}

// portalAccessLog logs a portal request without its query
func portalAccessLog(logger *zap.SugaredLogger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		logger.Infow("portal request",
			"server", "portal",
			"host", c.Request.Host,
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", c.Writer.Status(),
			"latency", time.Since(start).String(),
			"ip", c.ClientIP(),
		)
	}
}

// portalPlaceholder is served when no portal app is built
const portalPlaceholder = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Portal</title></head><body><p>The portal app is not built.</p></body></html>`

// portalSPA serves the built portal app with the policy of its csp meta
// tag as a header
type portalSPA struct {
	fsys  fs.FS
	index []byte
	csp   string
}

func newPortalSPA(fsys fs.FS, logger *zap.SugaredLogger) *portalSPA {
	s := &portalSPA{fsys: fsys}
	if fsys == nil {
		s.index = []byte(portalPlaceholder)
		s.csp = "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
		return s
	}
	policy, index, ok := frontend.ExtractCSPFromIndex(fsys, "index.html")
	if !ok {
		// without a policy the app is not served, the placeholder is
		logger.Warnw("the portal index.html has no csp meta, the portal app is not served")
		s.fsys = nil
		s.index = []byte(portalPlaceholder)
		s.csp = "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
		return s
	}
	if !strings.Contains(policy, "img-src") {
		policy += "; img-src 'self' data:"
	}
	s.index = index
	s.csp = policy + "; frame-ancestors 'none'; form-action 'self'"
	return s
}

func (s *portalSPA) serveIndex(c *gin.Context) {
	c.Header("Content-Security-Policy", s.csp)
	c.Header("Cache-Control", "no-cache")
	c.Data(http.StatusOK, "text/html; charset=utf-8", s.index)
}

// serve answers a file of the app, or the app shell for a page path
func (s *portalSPA) serve(c *gin.Context) {
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	p := c.Request.URL.Path
	if s.fsys != nil {
		name := strings.TrimPrefix(path.Clean("/"+p), "/")
		if name != "" && name != "index.html" && fs.ValidPath(name) && !hasDotSegment(name) {
			if st, err := fs.Stat(s.fsys, name); err == nil && !st.IsDir() {
				if strings.HasPrefix(name, "_app/immutable/") {
					c.Header("Cache-Control", "public, max-age=31536000, immutable")
				}
				c.FileFromFS(name, http.FS(s.fsys))
				return
			}
		}
	}
	// a page path ends with a slash or has no file extension
	if strings.HasSuffix(p, "/") || !strings.Contains(path.Base(p), ".") {
		s.serveIndex(c)
		return
	}
	c.AbortWithStatus(http.StatusNotFound)
}

// hasDotSegment reports whether a path has a part starting with a dot
func hasDotSegment(name string) bool {
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") {
			return true
		}
	}
	return false
}
