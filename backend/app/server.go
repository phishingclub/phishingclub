package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	textTmpl "text/template"
	"time"

	"github.com/go-errors/errors"
	"gopkg.in/yaml.v3"

	"github.com/caddyserver/certmagic"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/ipdata"
	"github.com/phishingclub/phishingclub/middleware"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/proxy"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/server"
	"github.com/phishingclub/phishingclub/service"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

const MAX_USER_AGENT_SAVED = 255

// Server is the public phishing server
type Server struct {
	HTTPServer            *http.Server
	HTTPSServer           *http.Server
	db                    *gorm.DB
	logger                *zap.SugaredLogger
	certMagicConfig       *certmagic.Config
	staticPath            string
	ownManagedTLSCertPath string
	controllers           *Controllers
	services              *Services
	repositories          *Repositories
	proxyServer           *proxy.ProxyHandler
	ja4Middleware         *middleware.JA4Middleware
	remoteBrowserWSPath   string
	reportPath            string
	ipTrust               utils.IPTrust
	// portalDispatch sends portal login hosts to the portal engine before
	// the phishing engine sees them, nil serves no portal
	portalDispatch *PortalDispatch
}

// SetPortalDispatch puts the portal host dispatch in front of the phishing
// engine of both servers, with the portal network filters checked on the
// visitor portalFilterVisitor reads. Call it before StartHTTP and StartHTTPS.
func (s *Server) SetPortalDispatch(d *PortalDispatch) {
	if s.services != nil && s.services.PortalAuth != nil {
		d.SetNetworkCheck(s.portalFilterVisitor, s.services.PortalAuth)
	}
	s.portalDispatch = d
}

// portalFilterVisitor collects what the portal network filters match a
// request on: the client IP by utils.StrictClientIP, which the portal
// session binding also uses, its country and ASNs, the JA4 fingerprint of
// the connection and the headers, without the internal fingerprint header
func (s *Server) portalFilterVisitor(r *http.Request) model.FilterVisitor {
	ip := utils.StrictClientIP(r, s.ipTrust)
	store := ipdata.Get()
	countryCode, _ := store.LookupCountry(ip)
	ja4 := ""
	if s.ja4Middleware != nil {
		if entry, ok := s.ja4Middleware.ConnectionFingerprints.Load(r.RemoteAddr); ok {
			if fp, ok := entry.(*middleware.FingerprintEntry); ok {
				ja4 = fp.Fingerprint
			}
		}
	}
	headers := r.Header.Clone()
	headers.Del(middleware.HeaderJA4)
	return model.FilterVisitor{
		IP:      ip,
		JA4:     ja4,
		Country: countryCode,
		ASNs:    store.LookupASNs(ip),
		Headers: headers,
	}
}

// handlerFor is the handler of a phishing server: the engine behind the
// portal host dispatch when there is one
func (s *Server) handlerFor(r *gin.Engine, isHTTPS bool) http.Handler {
	if s.portalDispatch == nil {
		return r
	}
	return s.portalDispatch.Handler(r, isHTTPS)
}

// NewServer returns a new server
// maxSubmitBody is the largest body a landing page takes in a submit
const maxSubmitBody = 32 << 20

func NewServer(
	staticPath string,
	ownManagedTLSCertPath string,
	db *gorm.DB,
	controllers *Controllers,
	services *Services,
	repositories *Repositories,
	logger *zap.SugaredLogger,
	certMagicConfig *certmagic.Config,
	remoteBrowserWSPath string,
	reportPath string,
	ipTrust utils.IPTrust,
) *Server {
	// setup ja4 middleware for tls fingerprinting
	ja4Middleware := middleware.NewJA4Middleware(logger)
	// setup goproxy-based proxy server
	proxyServer := proxy.NewProxyHandler(
		logger,
		services.ProxySessionManager,
		repositories.Page,
		repositories.CampaignRecipient,
		repositories.Campaign,
		repositories.CampaignTemplate,
		repositories.Domain,
		repositories.Proxy,
		repositories.Identifier,
		services.Campaign,
		services.Template,
		services.IPAllowList,
		repositories.Option,
		services.Option,
		services.Script,
		ipTrust,
	)

	// setup proxy session cleanup routine
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				proxyServer.CleanupExpiredSessions()
			}
		}
	}()

	return &Server{
		staticPath:            staticPath,
		ownManagedTLSCertPath: ownManagedTLSCertPath,
		db:                    db,
		controllers:           controllers,
		services:              services,
		repositories:          repositories,
		logger:                logger,
		certMagicConfig:       certMagicConfig,
		proxyServer:           proxyServer,
		ja4Middleware:         ja4Middleware,
		remoteBrowserWSPath:   remoteBrowserWSPath,
		reportPath:            reportPath,
		ipTrust:               ipTrust,
	}
}

// defaultServer creates a new default HTTP server
// skipFirstTLS sets a writer that ignores the first TLS handshake error and then
// replaces the logger with the normal logger, this is a hack to fix a annoying output
// created from the port ready probing done while booting the application
func (s *Server) defaultServer(handler http.Handler, skipFirstTLS bool) *http.Server {
	server := &http.Server{
		Handler: handler,
		// The maximum duration for reading the entire request, including the request line, headers, and body
		ReadTimeout: 15 * time.Second,
		// The maximum duration for writing the entire response, including the response headers and body
		WriteTimeout: 15 * time.Second, // Timeout for writing the response
		// The maximum duration to wait for the next request when the connection is in the idle state
		IdleTimeout: 10 * time.Second,
		// The maximum duration for reading the request headers.
		ReadHeaderTimeout: 2 * time.Second,
		// Maximum size of request headers (512 KB)
		MaxHeaderBytes: 1 << 19,
		ErrorLog:       log.New(&fwdToZapWriter{logger: s.logger}, "", 0),
	}
	if skipFirstTLS {
		server.ErrorLog = log.New(
			&SkipFirstTlsToZapWriter{
				logger:    s.logger,
				serverPtr: server,
			}, "", 0,
		)
	}
	return server
}

// getHostOnly returns the lowercase host part of the request host. Domain
// names are stored lowercase and hostnames are case insensitive, so a client
// that keeps the case of a link (mIcrosoft.com) still matches its domain.
func (s *Server) getHostOnly(host string) (string, error) {
	return hostOnly(host)
}

// testConnection tests the connection to the server
// it starts a gorutine that attempts to connect via. tcp 3 times and
// it returns a channel that will be called with the result
func (s *Server) testTCPConnection(identifier string, addr string) chan server.StartupMessage {
	c := server.NewStartupMessageChannel()
	go func() {
		s.logger.Debugw("testing connection",
			"server", identifier,
		)
		attempts := 1
		for {
			dialer := &net.Dialer{
				Timeout:   time.Second,
				KeepAlive: time.Second,
			}
			conn, err := dialer.Dial("tcp", addr)
			if err != nil {
				s.logger.Debugw(
					"failed to connect to server",
					"server", identifier,
					"attempt", attempts,
					"error", err,
				)
				time.Sleep(1 * time.Second)
				if attempts == 3 {
					c <- server.NewStartupMessage(
						false,
						fmt.Errorf("failed to connect to %s server", identifier),
					)
					break
				}
				attempts += 1
				continue
			}
			// #nosec
			conn.Close()
			c <- server.NewStartupMessage(true, nil)
			break
		}

	}()
	return c
}

// assetServeResult is the outcome of an asset request
type assetServeResult int

const (
	// assetNotFound means there is no asset file at the path
	assetNotFound assetServeResult = iota
	// assetServed means the file was sent
	assetServed
	// assetDenied means there is a file but the visitor did not pass its allow
	// deny lists. The visitor must get the same response as when there is no
	// file, and a shared file at the same path must not be used instead.
	assetDenied
)

// assetFilteredCacheControl is sent with a file that has allow deny lists, so
// a shared cache can not give an allowed response to a denied visitor. A
// Cache-Control header set on the asset replaces it.
const assetFilteredCacheControl = "private, no-store"

// checkAndServeAssets checks if the request is for an asset file of the
// domain or a shared asset file and serves it when the visitor may get it.
// Nothing is written to the response unless the file is served.
func (s *Server) checkAndServeAssets(c *gin.Context, host string, domainID *uuid.UUID) assetServeResult {
	// create root filesystem for asset validation
	root, err := os.OpenRoot(s.staticPath)
	if err != nil {
		s.logger.Infow("failed to open static path root",
			"error", err,
		)
		return assetNotFound
	}
	defer root.Close()

	// validate host folder path is safe
	_, err = root.Stat(host)
	if err != nil && !os.IsNotExist(err) {
		s.logger.Infow("insecure host path attempted",
			"host", host,
			"error", err,
		)
		return assetNotFound
	}

	// clean path and remove leading slash
	cleanPath := strings.TrimPrefix(filepath.Clean(c.Request.URL.Path), "/")

	// validate full path is safe by checking it against root
	fullRelativePath := filepath.Join(host, cleanPath)
	_, err = root.Stat(fullRelativePath)
	if err != nil && !os.IsNotExist(err) {
		s.logger.Infow("insecure path attempted on asset",
			"path", fullRelativePath,
			"error", err,
		)
		return assetNotFound
	}

	// check if file exists and get info through root
	fullRelativePathForFile := filepath.Join(host, cleanPath)
	info, err := root.Stat(fullRelativePathForFile)
	if err != nil {
		s.logger.Debugw("not found on domain: %s",
			"path", fullRelativePathForFile,
		)
		// check if this is a global asset
		return s.checkAndServeSharedAsset(c)
	}
	if info.IsDir() {
		return assetNotFound
	}

	// open and serve file through root to maintain security boundaries
	file, err := root.Open(fullRelativePathForFile)
	if err != nil {
		s.logger.Infow("failed to open file through root",
			"path", fullRelativePathForFile,
			"error", err,
		)
		return assetNotFound
	}
	defer file.Close()

	var settings *model.AssetServeSettings
	filtered := false
	if domainID != nil {
		assetPath := filepath.ToSlash(cleanPath)
		var allowed bool
		settings, filtered, allowed = s.checkAssetAccess(
			c,
			fullRelativePathForFile,
			func() (*model.AssetServeSettings, error) {
				return s.repositories.Asset.GetServeSettingsForDomainAsset(c.Request.Context(), domainID, assetPath)
			},
			func() ([]uuid.UUID, error) {
				return s.repositories.Asset.GetFilteredAssetIDsForDomainAsset(c.Request.Context(), domainID, assetPath)
			},
		)
		if !allowed {
			return assetDenied
		}
	}
	s.writeAsset(c, settings, filtered, cleanPath, info.Size(), file)
	return assetServed
}

// checkAssetAccess gets the serve settings of an asset file and decides if the
// visitor may get it. lookup gets the serve settings together with the ids of
// the filtered rows. When lookup fails the file is served with the default
// settings, but only when filteredOnly can tell that it has no allow deny
// lists, or when the visitor passes them. When that can not be told the
// visitor is denied. filtered reports whether the file has allow deny lists.
func (s *Server) checkAssetAccess(
	c *gin.Context,
	logPath string,
	lookup func() (*model.AssetServeSettings, error),
	filteredOnly func() ([]uuid.UUID, error),
) (settings *model.AssetServeSettings, filtered bool, allowed bool) {
	settings, err := lookup()
	var filteredIDs []uuid.UUID
	if err != nil {
		s.logger.Errorw("failed to get asset serve settings, serving with defaults if not filtered",
			"path", logPath,
			"error", err,
		)
		settings = nil
		filteredIDs, err = filteredOnly()
		if err != nil {
			s.logger.Errorw("failed to get asset filters, denying visitor",
				"path", logPath,
				"error", err,
			)
			return nil, true, false
		}
	} else if settings != nil {
		filteredIDs = settings.FilteredAssetIDs
	}
	if len(filteredIDs) == 0 {
		return settings, false, true
	}
	if !s.assetFiltersAllow(c, logPath, filteredIDs) {
		return nil, true, false
	}
	return settings, true, true
}

// assetFiltersAllow reports whether the visitor passes the allow deny lists
// of every asset row. Each row is evaluated on its own lists, so the visitor
// is denied when the lists of any row deny it. Any error denies the visitor.
func (s *Server) assetFiltersAllow(c *gin.Context, logPath string, assetIDs []uuid.UUID) bool {
	lists, err := s.repositories.Asset.GetAllowDenyByAssetIDs(c.Request.Context(), assetIDs)
	if err != nil {
		s.logger.Errorw("failed to get asset allow deny lists, denying visitor",
			"path", logPath,
			"error", err,
		)
		return false
	}
	visitor := s.newFilterVisitor(c, utils.ExtractClientIP(c.Request, s.ipTrust))
	for _, assetID := range assetIDs {
		filters := lists[assetID]
		if len(filters) == 0 {
			continue
		}
		allowed, _, err := model.EvaluateFilters(filters, visitor)
		if err != nil {
			s.logger.Errorw("failed to evaluate asset filters, denying visitor",
				"path", logPath,
				"assetID", assetID.String(),
				"error", err,
			)
			return false
		}
		if !allowed {
			s.logger.Debugw("asset filter denied visitor",
				"path", logPath,
				"assetID", assetID.String(),
				"ip", visitor.IP,
				"ja4", visitor.JA4,
				"country", visitor.Country,
			)
			return false
		}
	}
	return true
}

// newFilterVisitor collects what allow deny lists match a request on: the IP,
// the JA4 fingerprint, the country and the ASNs of the IP, and the headers
func (s *Server) newFilterVisitor(c *gin.Context, ip string) model.FilterVisitor {
	store := ipdata.Get()
	countryCode, _ := store.LookupCountry(ip)
	return model.FilterVisitor{
		IP:      ip,
		JA4:     middleware.GetJA4FromContext(c),
		Country: countryCode,
		ASNs:    store.LookupASNs(ip),
		Headers: c.Request.Header,
	}
}

// writeAsset sends an asset file with its serve settings. A file with allow
// deny lists is marked as not to be stored by caches.
func (s *Server) writeAsset(
	c *gin.Context,
	settings *model.AssetServeSettings,
	filtered bool,
	cleanPath string,
	size int64,
	file io.Reader,
) {
	if filtered {
		c.Header("Cache-Control", assetFilteredCacheControl)
	}
	contentType := applyAssetServeSettings(c, settings, mime.TypeByExtension(filepath.Ext(cleanPath)))
	c.DataFromReader(http.StatusOK, size, contentType, file, nil)
}

// applyAssetServeSettings sets the response content type and the custom
// headers of an asset. The content type is set first and the custom headers
// after, so a custom header replaces any earlier value for the same name.
// A header name used more than once is sent once per value. With no settings
// only the default content type is set. It returns the content type in use.
func applyAssetServeSettings(
	c *gin.Context,
	settings *model.AssetServeSettings,
	defaultContentType string,
) string {
	contentType := defaultContentType
	if settings != nil && settings.ContentType != "" {
		contentType = settings.ContentType
	}
	c.Header("Content-Type", contentType)
	if settings == nil {
		return contentType
	}
	header := c.Writer.Header()
	replaced := map[string]bool{}
	for _, h := range settings.Headers {
		key := http.CanonicalHeaderKey(h.Key)
		// stored headers are validated on save, this check only guards against
		// a row that was changed outside the application
		if model.ValidateAssetHeader(key, h.Value) != nil {
			continue
		}
		if !replaced[key] {
			header.Del(key)
			replaced[key] = true
		}
		header.Add(key, h.Value)
	}
	return contentType
}

// checkAndServeSharedAsset checks if the request is for a shared asset file
// and serves it when the visitor may get it
func (s *Server) checkAndServeSharedAsset(c *gin.Context) assetServeResult {
	// create root filesystem for secure shared asset validation
	root, err := os.OpenRoot(s.staticPath)
	if err != nil {
		s.logger.Infow("failed to open static path root",
			"error", err,
		)
		return assetNotFound
	}
	defer root.Close()

	// validate shared folder path is safe
	_, err = root.Stat("shared")
	if err != nil && !os.IsNotExist(err) {
		s.logger.Infow("insecure shared path",
			"error", err,
		)
		return assetNotFound
	}

	// clean path and remove leading slash
	cleanPath := strings.TrimPrefix(filepath.Clean(c.Request.URL.Path), "/")

	// validate full path is safe by checking it against root
	fullRelativePath := filepath.Join("shared", cleanPath)
	_, err = root.Stat(fullRelativePath)
	if err != nil && !os.IsNotExist(err) {
		s.logger.Infow("insecure shared asset path",
			"path", fullRelativePath,
			"error", err,
		)
		return assetNotFound
	}

	// check if file exists and get info through root
	sharedRelativePath := filepath.Join("shared", cleanPath)
	info, err := root.Stat(sharedRelativePath)
	if err != nil {
		return assetNotFound
	}
	if info.IsDir() {
		return assetNotFound
	}

	// open and serve file through root to maintain security boundaries
	file, err := root.Open(sharedRelativePath)
	if err != nil {
		s.logger.Infow("failed to open shared file through root",
			"path", sharedRelativePath,
			"error", err,
		)
		return assetNotFound
	}
	defer file.Close()

	assetPath := filepath.ToSlash(cleanPath)
	settings, filtered, allowed := s.checkAssetAccess(
		c,
		sharedRelativePath,
		func() (*model.AssetServeSettings, error) {
			return s.repositories.Asset.GetServeSettingsForSharedAsset(c.Request.Context(), assetPath)
		},
		func() ([]uuid.UUID, error) {
			return s.repositories.Asset.GetFilteredAssetIDsForSharedAsset(c.Request.Context(), assetPath)
		},
	)
	if !allowed {
		return assetDenied
	}
	s.writeAsset(c, settings, filtered, cleanPath, info.Size(), file)
	return assetServed
}

// Handler is middleware that takes care of everything related to incoming phishing requests
// checks if the domain is valid and usable
// checks if the request is for a phishing page
// checks if the request is for a assets
// checks if the request should be redirected
// checks if the request is for a static page or static not found page
func (s *Server) Handler(c *gin.Context) {
	// lowercase the request host so the proxy and every later step, which read
	// the request host directly, see the same form as the domain lookup
	c.Request.Host = strings.ToLower(c.Request.Host)
	// pass through to the explicit Gin route for the victim remote browser WS endpoint
	if strings.HasPrefix(c.Request.URL.Path, "/"+s.remoteBrowserWSPath+"/") {
		c.Next()
		return
	}

	// SCIM provisioning paths are handled by explicit Gin routes; anything under
	// this prefix that did not match a route (wrong method or sub-path) falls
	// through to the not-found handler instead of the phishing catch-all.
	if strings.HasPrefix(c.Request.URL.Path, scimPathPrefix) {
		c.Next()
		return
	}

	if fingerprint := s.setJA4(c); fingerprint != "" {
		s.logger.Debugw("ja4 fingerprint injected",
			"fingerprint", fingerprint,
			"remoteAddr", c.Request.RemoteAddr,
			"path", c.Request.URL.Path,
			"host", c.Request.Host,
		)
	}

	// add error recovery for handler
	defer func() {
		if r := recover(); r != nil {
			// no query, user agent or address: they tell who made the request
			s.logger.Errorw("panic in handler",
				"panic", r,
				"host", c.Request.Host,
				"path", server.LoggedPath(c.Request),
				"method", c.Request.Method,
				"stack", string(debug.Stack()),
			)
			c.Status(http.StatusInternalServerError)
			c.Abort()
		}
	}()

	host, err := s.getHostOnly(c.Request.Host)
	if err != nil {
		s.logger.Debugw("failed to parse host",
			"rawHost", c.Request.Host,
			"error", err,
		)
		c.Status(http.StatusNotFound)
		c.Abort()
		return
	}

	// check if the domain is valid
	// use DB directly here to avoid getting unnecessary data
	// as a domain contains big blobs for static content
	var domain *database.Domain
	res := s.db.
		Select("id, name, type, proxy_id, proxy_target_domain, host_website, redirect_url").
		Where("name = ?", host).
		First(&domain)

	if res.RowsAffected == 0 {
		s.logger.Debug("domain not found")
		c.Status(http.StatusNotFound)
		c.Abort()
		return
	}

	// a company portal login host serves nothing on the phishing engine, it
	// answers as an unknown host
	if domain.Type == model.DomainTypePortal {
		c.Status(http.StatusNotFound)
		c.Abort()
		return
	}

	// check if this is a proxy domain - if so, handle it with proxy server
	if domain.Type == "proxy" {
		s.logger.Debugw("handling proxy domain request",
			"host", host,
			"targetDomain", domain.ProxyTargetDomain,
			"path", c.Request.URL.Path,
		)
		err = s.proxyServer.HandleHTTPRequest(c.Writer, c.Request, domain)
		if err != nil {
			s.logger.Errorw("failed to handle proxy request",
				"error", server.ErrorForLog(err),
				"host", host,
			)
			c.Status(http.StatusInternalServerError)
		}
		c.Abort()
		return
	}

	// check if the request is for a tacking pixel
	if c.Request.URL.Path == "/wf/open" {
		s.controllers.Campaign.TrackingPixel(c)
		c.Abort()
		return
	}

	// check if the request is for the recipient report endpoint. the leading path
	// segment is randomised per instance (seeded at first startup) so it can not be
	// predicted, followed by a literal /report marker
	if c.Request.URL.Path == "/"+s.reportPath+"/report" {
		s.controllers.Campaign.Report(c)
		c.Abort()
		return
	}

	// check if the request is for a phishing page or is denied by allow/deny list
	// this must come BEFORE proxy cookie check to ensure initial requests with campaign recipient IDs
	// are treated as initial requests even if they have existing proxy cookies
	isRequestForPhishingPageOrDenied, err := s.checkAndServePhishingPage(c, domain)
	if err != nil {
		s.logger.Errorw("failed to serve phishing page",
			"error", utils.RedactCredentialsFromString(err.Error()),
		)
		c.Status(http.StatusInternalServerError)
		c.Abort()
		return
	}
	// if this was a request for the phishing page and there was no error
	if isRequestForPhishingPageOrDenied {
		return
	}

	// check for proxy cookie - only if this wasn't a phishing page request
	// this ensures that requests with campaign recipient IDs are handled as initial requests
	if s.proxyServer.IsValidProxyCookie(s.getProxyCookieValue(c)) {
		err = s.proxyServer.HandleHTTPRequest(c.Writer, c.Request, domain)
		if err != nil {
			s.logger.Errorw("failed to handle proxy request",
				"error", server.ErrorForLog(err),
			)
			c.Status(http.StatusInternalServerError)
		}
		c.Abort()
		return
	}
	// check if the request is for assets. A denied asset continues below
	// exactly like a path without a file
	if s.checkAndServeAssets(c, host, &domain.ID) == assetServed {
		s.logger.Debug("served static asset")
		c.Abort()
		return
	}
	// check if the request should be redirected
	if status, ok := domainRedirectStatus(host, c.Request.URL.Path, domain.RedirectURL); ok {
		c.Redirect(status, domain.RedirectURL)
		c.Abort()
		return
	}
	// check if the domain should serve static content
	if !domain.HostWebsite {
		s.logger.Debugw("404 - Domain does not serve static content",
			"host", host,
		)
		c.Status(http.StatusNotFound)
		c.Abort()
		return
	}
	// check if the path is a OK page or not found
	if c.Request.URL.Path != "/" {
		res := s.db.
			Select("page_not_found_content").
			Where("name = ?", host).
			First(&domain)

		if res.RowsAffected == 0 {
			s.logger.Errorw("domain page unexpectedly not found",
				"host", host,
			)
			c.Status(http.StatusInternalServerError)
			c.Abort()
			return
		}
		// TODO extract this into another method, maybe file
		t, err := textTmpl.
			New("staticContent").
			Funcs(service.TemplateFuncs()).
			Parse(string(domain.PageNotFoundContent))

		if err != nil {
			s.logger.Errorw("failed to parse static content template",
				"error", err,
			)
			c.Status(http.StatusInternalServerError)
			return
		}
		var buf bytes.Buffer
		err = t.Execute(&buf, map[string]any{
			"Domain":  host,
			"BaseURL": "https://" + host + "/",
			"URL":     c.Request.URL.String(),
		})
		if err != nil {
			s.logger.Errorw("failed to execute static content template",
				"error", err,
			)
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Data(
			http.StatusNotFound,
			"text/html; charset=utf-8",
			[]byte(buf.Bytes()),
		)
		c.Abort()
		return
	}
	// serve the static page
	res = s.db.
		Select("page_content").
		Where("name = ?", host).
		First(&domain)

	if res.RowsAffected == 0 {
		s.logger.Errorw("static page was unexpectedly not found",
			"host", host,
		)
		c.Status(http.StatusInternalServerError)
		c.Abort()
		return
	}
	t, err := textTmpl.
		New("staticContent").
		Funcs(service.TemplateFuncs()).
		Parse(domain.PageContent)

	if err != nil {
		s.logger.Errorw("failed to parse static content template",
			"error", errs.Wrap(err),
		)
		c.Status(http.StatusInternalServerError)
		return
	}
	buf := &bytes.Buffer{}
	err = t.Execute(buf, map[string]any{
		"Domain":  host,
		"BaseURL": "https://" + host + "/",
		"URL":     "https://" + host + c.Request.URL.String(),
	})
	if err != nil {
		s.logger.Errorw("failed to execute static content template",
			"error", errs.Wrap(err),
		)
		c.Status(http.StatusInternalServerError)
		return
	}

	c.Data(
		http.StatusOK,
		"text/html; charset=utf-8",
		buf.Bytes(),
	)
	c.Abort()
}

// domainRedirectStatus returns the status to use for a domain redirect and
// false when no redirect should be sent. A target that points back at the
// requested path is skipped so it can not loop. A path on the same host uses
// 302 so browsers do not cache it, an absolute url keeps 301.
func domainRedirectStatus(host, requestPath, target string) (int, bool) {
	if target == "" {
		return 0, false
	}
	u, err := url.Parse(target)
	if err != nil {
		return 0, false
	}
	samePath := cleanURLPath(u.Path) == cleanURLPath(requestPath)
	if u.Scheme == "" && u.Host == "" {
		if samePath {
			return 0, false
		}
		return http.StatusFound, true
	}
	if samePath && strings.EqualFold(u.Hostname(), host) {
		return 0, false
	}
	return http.StatusMovedPermanently, true
}

// cleanURLPath cleans a url path so equal paths compare equal.
func cleanURLPath(p string) string {
	if p == "" {
		return "/"
	}
	return path.Clean("/" + p)
}

// handlerNotFound handles the request for a not found page
func (s *Server) handlerNotFound(c *gin.Context) {
	host, err := s.getHostOnly(c.Request.Host)
	if err != nil {
		s.logger.Debugw("failed to parse host",
			"host", c.Request.Host,
			"error", err,
		)
		c.Status(http.StatusNotFound)
		return
	}
	var domain *database.Domain
	res := s.db.
		Select("page_not_found_content").
		Where("name = ?", host).
		Find(&domain)

	if res.RowsAffected == 0 {
		s.logger.Debugw("host not found",
			"host", host,
		)
		c.Status(http.StatusNotFound)
		return
	}
	t := textTmpl.New("staticContent")
	t = t.Funcs(service.TemplateFuncs())
	tmpl, err := t.Parse(string(domain.PageNotFoundContent))
	if err != nil {
		s.logger.Errorw("failed to parse static content template",
			"error", errs.Wrap(err),
		)
		c.Status(http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	err = tmpl.Execute(&buf, map[string]any{
		"Domain":  host,
		"BaseURL": "https://" + host + "/",
		"URL":     c.Request.URL.String(),
	})
	if err != nil {
		s.logger.Errorw("failed to execute static content template",
			"error", err,
		)
		c.Status(http.StatusInternalServerError)
		return
	}
	c.Data(
		http.StatusNotFound,
		"text/html; charset=utf-8",
		[]byte(buf.Bytes()),
	)
}

// pageVisitEventName maps a page type to the campaign event recorded for a visit.
func pageVisitEventName(pageType string) string {
	switch pageType {
	case data.PAGE_TYPE_EVASION:
		return data.EVENT_CAMPAIGN_RECIPIENT_EVASION_PAGE_VISITED
	case data.PAGE_TYPE_BEFORE:
		return data.EVENT_CAMPAIGN_RECIPIENT_BEFORE_PAGE_VISITED
	case data.PAGE_TYPE_AFTER:
		return data.EVENT_CAMPAIGN_RECIPIENT_AFTER_PAGE_VISITED
	default:
		return data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED
	}
}

// trainingMilestoneEventName maps a page type to the training milestone recorded
// on top of the raw page visit for a training campaign. A lesson visit
// (before/landing) is training_started, the after page is training_completed. An
// empty string means the page type has no milestone.
func trainingMilestoneEventName(pageType string) string {
	switch pageType {
	case data.PAGE_TYPE_BEFORE, data.PAGE_TYPE_LANDING:
		return data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_STARTED
	case data.PAGE_TYPE_AFTER:
		return data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_COMPLETED
	default:
		return ""
	}
}

// applyEventAnonymization strips identity and stamps the recipient's pseudonym on an
// event for an anonymous campaign, so it stays countable but carries no identity. It
// does nothing for a normal campaign. Call before persisting an event.
func (s *Server) applyEventAnonymization(
	ctx context.Context,
	campaign *model.Campaign,
	campaignID uuid.UUID,
	recipientID uuid.UUID,
	event *model.CampaignEvent,
) {
	if campaign == nil {
		return
	}
	// resolve anonymity; if the flag is unset fall back to the db, and strip identity
	// if it still cannot be determined (fail closed)
	isAnon, err := campaign.IsAnonymous.Get()
	if err != nil {
		isAnon, err = s.repositories.Campaign.IsAnonymousByID(ctx, &campaignID)
		if err != nil {
			s.logger.Errorw("failed to resolve campaign anonymity, stripping identity", "error", err)
			event.Anonymize(nil)
			return
		}
	}
	if !isAnon {
		return
	}
	// strip identity and attach the pseudonym if it loads; on failure the event is
	// stored uncounted rather than with identity (fail closed)
	cr, err := s.repositories.CampaignRecipient.GetByCampaignAndRecipientID(
		ctx,
		&campaignID,
		&recipientID,
		&repository.CampaignRecipientOption{},
	)
	if err != nil {
		s.logger.Errorw("failed to load pseudonym for anonymous event, storing without identity", "error", err)
		event.Anonymize(nil)
		return
	}
	aid, err := cr.AnonymizedID.Get()
	if err != nil {
		event.Anonymize(nil)
		return
	}
	event.Anonymize(&aid)
}

// pageEvents records the events of the page requests of one send. A send with
// a pseudonym has no person link, see service.UnlinkedAnonymousProgramSend:
// its events carry the pseudonym only and no webhook or script runs, the same
// as for every event of a single recipient on an anonymous campaign.
type pageEvents struct {
	s           *Server
	campaign    *model.Campaign
	campaignID  uuid.UUID
	recipientID uuid.UUID
	pseudonym   *uuid.UUID
}

// sendPerson returns the recipient to render the pages of a send with and the
// event recorder of the send. A send with a person link gives a nil recipient,
// which the caller reads. A send without one gives an empty recipient, so
// every personal field renders as an empty string, when it is an unlinked
// send of an anonymous program. Any other send without a person gives false.
func (s *Server) sendPerson(
	ctx context.Context,
	campaign *model.Campaign,
	campaignID uuid.UUID,
	campaignRecipient *model.CampaignRecipient,
) (*model.Recipient, *pageEvents, bool) {
	ev := &pageEvents{s: s, campaign: campaign, campaignID: campaignID}
	if recipientID, err := campaignRecipient.RecipientID.Get(); err == nil {
		ev.recipientID = recipientID
		return nil, ev, true
	}
	pseudonym, ok := service.UnlinkedAnonymousProgramSend(ctx, s.repositories.Program, campaign, campaignRecipient)
	if !ok {
		return nil, nil, false
	}
	ev.pseudonym = &pseudonym
	return &model.Recipient{}, ev, true
}

// recipientRef is the recipient id an event is created with, none for a
// send without a person link
func (p *pageEvents) recipientRef() *uuid.UUID {
	if p.pseudonym != nil {
		return nil
	}
	id := p.recipientID
	return &id
}

// anonymize strips identity from an event of an anonymous campaign before it
// is saved, see applyEventAnonymization
func (p *pageEvents) anonymize(ctx context.Context, event *model.CampaignEvent) {
	if p.pseudonym != nil {
		event.Anonymize(p.pseudonym)
		return
	}
	p.s.applyEventAnonymization(ctx, p.campaign, p.campaignID, p.recipientID, event)
}

// hasEvent reports whether the send already has an event of the given type.
// The events of an anonymous campaign carry the pseudonym and no recipient id,
// so they are looked up by the pseudonym of the send, which is the one
// applyEventAnonymization stores them with.
func (p *pageEvents) hasEvent(ctx context.Context, eventID *uuid.UUID) (bool, error) {
	if p.pseudonym != nil {
		return p.s.repositories.Campaign.HasEventByAnonymizedID(ctx, &p.campaignID, p.pseudonym, eventID)
	}
	isAnon, err := p.campaign.IsAnonymous.Get()
	if err != nil {
		isAnon, err = p.s.repositories.Campaign.IsAnonymousByID(ctx, &p.campaignID)
		if err != nil {
			return false, errs.Wrap(err)
		}
	}
	if !isAnon {
		return p.s.repositories.Campaign.HasMessageReadEvent(ctx, &p.campaignID, &p.recipientID, eventID)
	}
	cr, err := p.s.repositories.CampaignRecipient.GetByCampaignAndRecipientID(
		ctx,
		&p.campaignID,
		&p.recipientID,
		&repository.CampaignRecipientOption{},
	)
	if err != nil {
		return false, errs.Wrap(err)
	}
	aid, err := cr.AnonymizedID.Get()
	if err != nil {
		// an event without a pseudonym is stored uncounted and can not be found
		return false, nil
	}
	return p.s.repositories.Campaign.HasEventByAnonymizedID(ctx, &p.campaignID, &aid, eventID)
}

// webhooks runs the webhooks and scripts of an event, none for a send without
// a person link
func (p *pageEvents) webhooks(eventName string, capturedData map[string]interface{}) error {
	if p.pseudonym != nil {
		return nil
	}
	return p.s.services.Campaign.HandleWebhooks(
		// TODO this should be tied to a application wide context not the request
		context.TODO(),
		&p.campaignID,
		&p.recipientID,
		eventName,
		capturedData,
	)
}

// emitTrainingMilestoneIfNeeded records a training_started or training_completed
// event for a training campaign, at most once per recipient. The raw page visit
// event is still recorded separately, so this adds a deduplicated milestone on
// top of it rather than replacing it.
func (s *Server) emitTrainingMilestoneIfNeeded(
	c *gin.Context,
	campaign *model.Campaign,
	campaignRecipient *model.CampaignRecipient,
	campaignRecipientIDPtr *uuid.UUID,
	ev *pageEvents,
	pageType string,
) error {
	isTraining := false
	if v, err := campaign.IsTraining.Get(); err == nil {
		isTraining = v
	}
	if !isTraining {
		return nil
	}
	milestoneName := trainingMilestoneEventName(pageType)
	if milestoneName == "" {
		return nil
	}
	milestoneEventID := cache.EventIDByName[milestoneName]
	if milestoneEventID == nil {
		return nil
	}
	campaignID := ev.campaignID
	recipientID := ev.recipientID
	// a milestone is recorded once per recipient per campaign. an anonymous
	// campaign's events carry the pseudonym rather than a recipient id, so dedup on
	// that; otherwise a milestone would be recorded on every page visit.
	var has bool
	var err error
	if ev.pseudonym != nil {
		has, err = s.repositories.Campaign.HasEventByAnonymizedID(c, &campaignID, ev.pseudonym, milestoneEventID)
	} else if isAnon, _ := campaign.IsAnonymous.Get(); isAnon {
		if cr, crErr := s.repositories.CampaignRecipient.GetByCampaignAndRecipientID(c, &campaignID, &recipientID, &repository.CampaignRecipientOption{}); crErr == nil {
			if aid, aerr := cr.AnonymizedID.Get(); aerr == nil {
				has, err = s.repositories.Campaign.HasEventByAnonymizedID(c, &campaignID, &aid, milestoneEventID)
			}
		}
	} else {
		has, err = s.repositories.Campaign.HasEvent(c, &campaignID, &recipientID, milestoneEventID)
	}
	if err != nil {
		s.logger.Errorw("failed to check for existing training milestone event", "error", err)
		// continue and attempt to create it
	}
	if has {
		return nil
	}
	eventID := uuid.New()
	clientIP := vo.NewOptionalString64Must(utils.ExtractClientIP(c.Request, s.ipTrust))
	userAgent := vo.NewOptionalString255Must(utils.Substring(c.Request.UserAgent(), 0, MAX_USER_AGENT_SAVED))
	event := &model.CampaignEvent{
		ID:          &eventID,
		CampaignID:  &campaignID,
		RecipientID: ev.recipientRef(),
		IP:          clientIP,
		UserAgent:   userAgent,
		EventID:     milestoneEventID,
		Data:        vo.NewEmptyOptionalString1MB(),
		Metadata:    model.ExtractCampaignEventMetadata(c, campaign),
	}
	ev.anonymize(c, event)
	if err := s.repositories.Campaign.SaveEventIfOpen(c, event); err != nil {
		// the campaign closed since the request began, nothing is recorded
		if errors.Is(err, repository.ErrEventCampaignClosed) {
			return nil
		}
		return fmt.Errorf("failed to save training milestone event: %s", err)
	}
	// let the milestone become the notable event so completion outranks the raw
	// page visit for this recipient
	if campaignRecipient != nil && campaignRecipientIDPtr != nil {
		currentNotableEventID, _ := campaignRecipient.NotableEventID.Get()
		if cache.IsMoreNotableCampaignRecipientEventID(&currentNotableEventID, milestoneEventID) {
			campaignRecipient.NotableEventID.Set(*milestoneEventID)
			if err := s.repositories.CampaignRecipient.UpdateNotableEventByID(c, campaignRecipientIDPtr, milestoneEventID); err != nil {
				s.logger.Errorw("failed to update notable event for training milestone", "error", err)
			}
		}
	}
	if err := ev.webhooks(milestoneName, nil); err != nil {
		return fmt.Errorf("failed to handle webhooks for training milestone: %s", err)
	}
	return nil
}

// checkAndServePhishingPage serves a phishing page
// returns a bool if the request was for a phishing page
// and an error if there was an error
// serveExpiredPage writes the clean page a link that is no longer served
// returns, the same page the proxy serves for a send that lost its person
// link. It carries no identity and stores nothing.
func (s *Server) serveExpiredPage(c *gin.Context) {
	body := "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\">" +
		"<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">" +
		"<title>Link expired</title></head><body><p>This link has expired.</p></body></html>"
	c.Data(http.StatusGone, "text/html; charset=utf-8", []byte(body))
}

// liveRecipientPageFuncs are the template function names that drive a live
// session against the real person: the Microsoft device code functions and the
// remote browser script. A page that uses any of them can not be served to a
// send that lost its person link.
var liveRecipientPageFuncs = []string{
	"MicrosoftDeviceCode",
	"DeviceCodeCaptured",
	"RemoteBrowserScript",
}

// pageUsesLiveRecipientFuncs reports whether the page content uses a function
// that drives a live session against the real person
func pageUsesLiveRecipientFuncs(page *model.Page) bool {
	content, err := page.Content.Get()
	if err != nil {
		return false
	}
	body := content.String()
	for _, name := range liveRecipientPageFuncs {
		if strings.Contains(body, name) {
			return true
		}
	}
	return false
}

// templateUsesLiveRecipientFuncs reports whether any page a send of the
// campaign can be served uses a function that drives a live session against
// the real person. It reads the before, landing and after pages of the
// template and the evasion and deny pages of the campaign, and stores
// nothing. A missing page is skipped.
func (s *Server) templateUsesLiveRecipientFuncs(
	c *gin.Context,
	cTemplate *model.CampaignTemplate,
	campaign *model.Campaign,
) (bool, error) {
	pageIDs := []nullable.Nullable[uuid.UUID]{
		cTemplate.BeforeLandingPageID,
		cTemplate.LandingPageID,
		cTemplate.AfterLandingPageID,
		campaign.EvasionPageID,
		campaign.DenyPageID,
	}
	for _, idField := range pageIDs {
		id, err := idField.Get()
		if err != nil {
			continue
		}
		page, err := s.repositories.Page.GetByID(c, &id, &repository.PageOption{})
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			return false, errs.Wrap(err)
		}
		if pageUsesLiveRecipientFuncs(page) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Server) checkAndServePhishingPage(
	c *gin.Context,
	domain *database.Domain,
) (bool, error) {
	// get campaign recipient from URL parameters
	campaignRecipient, _, err := server.GetCampaignRecipientFromURLParams(
		c,
		c.Request,
		s.repositories.Identifier,
		s.repositories.CampaignRecipient,
		domain,
		true,
	)
	if err != nil {
		s.logger.Debugw("failed to get campaign recipient from URL parameters",
			"error", err,
		)
		return false, errs.Wrap(err)
	}
	if campaignRecipient == nil {
		s.logger.Debugw("'campaignrecipient' not found")
		return false, nil
	}

	campaignRecipientID := campaignRecipient.ID.MustGet()
	campaignRecipientIDPtr := &campaignRecipientID
	// at this point we know which url param matched the campaignrecipientID, however
	// it could have been any available identifier and not the one matching the campaign template
	// it is possible now to check if it is correct, however it does not matter as the campaign
	// recipient is already found
	campaignID := campaignRecipient.CampaignID.MustGet()
	campaign, err := s.repositories.Campaign.GetByID(
		c,
		&campaignID,
		&repository.CampaignOption{},
	)
	// if there was an error
	if err != nil {
		s.logger.Debugw("failed to get active campaign",
			"error", err,
		)
		return false, fmt.Errorf("failed to get active campaign and campaign recipient by public id: %s", err)
	}
	// check if the campaign is active
	if !campaign.IsActive() {
		s.logger.Debugw("campaign is not active",
			"campaignID", campaign.ID.MustGet(),
		)
		return false, nil
	}
	templateID, err := campaignRecipient.EffectiveTemplateID(campaign)
	if err != nil {
		s.logger.Debugw("campaign has no template",
			"error", err,
		)
		return false, nil
	}
	// the pages and email of the language stamped on the recipient, never of
	// a language from the request
	cTemplate, err := s.repositories.CampaignTemplate.GetByIDForLanguage(
		c,
		&templateID,
		campaignRecipient.StampedLanguage(),
		&repository.CampaignTemplateOption{
			WithIdentifier: true,
		},
	)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// the recipient's template was deleted, which is the same as no template
		s.logger.Debugw("campaign template not found",
			"templateID", templateID.String(),
		)
		return false, nil
	}
	if errors.Is(err, repository.ErrTemplateLanguageUnavailable) {
		// the recipient's language is gone, which is the same as no template.
		// the content of another language is never shown in its place
		s.logger.Debugw("campaign template has no usable content in the recipient language",
			"templateID", templateID.String(),
		)
		return false, nil
	}
	if err != nil {
		s.logger.Debugw("failed to get campaign template",
			"templateID", templateID.String(),
			"error", err,
		)
		return false, fmt.Errorf("failed to get campaign template: %s", err)
	}
	// check that the requesters IP is allow listed
	ip := utils.ExtractClientIP(c.Request, s.ipTrust)
	servedByIPFilter, err := s.checkIPFilter(c, ip, campaign, domain, &campaignID)
	if err != nil {
		return false, err
	}
	if servedByIPFilter {
		return true, nil
	}
	// get the recipient
	// if the recipient has been anonymized or removed, stop, unless the send
	// is one of an anonymous program that only lost its person link
	recipient, ev, ok := s.sendPerson(c, campaign, campaignID, campaignRecipient)
	if !ok {
		return false, nil
	}
	recipientID := ev.recipientID
	if ev.pseudonym == nil {
		var err error
		recipient, err = s.repositories.Recipient.GetByID(
			c,
			&recipientID,
			&repository.RecipientOption{},
		)
		if err != nil {
			return false, fmt.Errorf("failed to get recipient: %s", err)
		}
		// if the recipient has been disabled (deprovisioned) in the identity provider,
		// stop engaging them: no landing page, no proxy relay, no credential capture and
		// no event recording. Fall through to the normal not-found response.
		if recipient.ScimSoftDeletedAt != nil {
			s.logger.Debugw("recipient is scim-disabled, not serving phishing content",
				"campaignRecipientID", campaignRecipientID.String(),
			)
			return false, nil
		}
	}
	// a device code or remote browser page drives a live session against the
	// real person, which can not be stripped of identity, so it is never
	// served for a send that lost its person link after the identity
	// retention. a clean expired page is served instead, like the proxy, while
	// the program stays open. a normal page keeps working.
	if ev.pseudonym != nil {
		usesLive, err := s.templateUsesLiveRecipientFuncs(c, cTemplate, campaign)
		if err != nil {
			return false, err
		}
		if usesLive {
			s.serveExpiredPage(c)
			return true, nil
		}
	}
	// check for evasion page first
	var evasionPageID *uuid.UUID
	if v, err := campaign.EvasionPageID.Get(); err == nil {
		evasionPageID = &v
	}

	// figure out which page types this template has
	var beforePageID *uuid.UUID
	var beforeProxyID *uuid.UUID
	if v, err := cTemplate.BeforeLandingPageID.Get(); err == nil {
		beforePageID = &v
	} else if v, err := cTemplate.BeforeLandingProxyID.Get(); err == nil {
		beforeProxyID = &v
	}

	var landingPageID *uuid.UUID
	var landingProxyID *uuid.UUID
	if v, err := cTemplate.LandingPageID.Get(); err == nil {
		landingPageID = &v
	} else if v, err := cTemplate.LandingProxyID.Get(); err == nil {
		landingProxyID = &v
	} else {
		return false, fmt.Errorf("Template is incomplete, missing landing page or Proxy ID")
	}

	var afterPageID *uuid.UUID
	var afterProxyID *uuid.UUID
	if v, err := cTemplate.AfterLandingPageID.Get(); err == nil {
		afterPageID = &v
	} else if v, err := cTemplate.AfterLandingProxyID.Get(); err == nil {
		afterProxyID = &v
	}

	stateParamKey := cTemplate.StateIdentifier.Name.MustGet()
	pageTypeQuery := ""
	encryptedParam := c.Query(stateParamKey)
	secret := utils.UUIDToSecret(&campaignID)
	if v, err := utils.Decrypt(encryptedParam, secret); err == nil {
		pageTypeQuery = v
	}
	// if there is no page type then this is the before landing page or the landing page
	var pageID *uuid.UUID
	var proxyID *uuid.UUID
	nextPageType := ""
	currentPageType := ""

	/*
		s.logger.Debugw("determining page flow",
			"pageTypeQuery", pageTypeQuery,
			"hasBeforePage", beforePageID != nil,
			"hasBeforeProxy", beforeProxyID != nil,
			"hasLandingPage", landingPageID != nil,
			"hasLandingProxy", landingProxyID != nil,
			"hasAfterPage", afterPageID != nil,
			"hasAfterProxy", afterProxyID != nil,
			"campaignRecipientID", campaignRecipientID.String(),
		)
	*/

	if len(pageTypeQuery) == 0 {
		// check if there's an evasion page to serve first
		if evasionPageID != nil {
			pageID = evasionPageID
			s.logger.Debugw("initial request - serving evasion page",
				"pageID", pageID.String(),
			)
			currentPageType = data.PAGE_TYPE_EVASION
			// determine next page type based on template structure
			if beforePageID != nil || beforeProxyID != nil {
				nextPageType = data.PAGE_TYPE_BEFORE
			} else {
				nextPageType = data.PAGE_TYPE_LANDING
			}
		} else if beforePageID != nil || beforeProxyID != nil {
			if beforePageID != nil {
				pageID = beforePageID
				s.logger.Debugw("initial request - serving before landing page",
					"pageID", pageID.String(),
				)
			} else {
				proxyID = beforeProxyID
				s.logger.Debugw("initial request - serving before landing Proxy",
					"proxyID", proxyID.String(),
				)
			}
			currentPageType = data.PAGE_TYPE_BEFORE
			nextPageType = data.PAGE_TYPE_LANDING
		} else {
			if landingPageID != nil {
				pageID = landingPageID
				s.logger.Debugw("initial request - serving landing page",
					"pageID", pageID.String(),
				)
			} else {
				proxyID = landingProxyID
				s.logger.Debugw("initial request - serving landing Proxy",
					"proxyID", proxyID.String(),
				)
			}
			currentPageType = data.PAGE_TYPE_LANDING
			if afterPageID != nil || afterProxyID != nil {
				nextPageType = data.PAGE_TYPE_AFTER
			} else {
				nextPageType = data.PAGE_TYPE_DONE // landing page is final page
			}
		}
		// if there is a page type, then we use that
	} else {
		switch pageTypeQuery {
		// this is set if the previous page was an evasion page
		case data.PAGE_TYPE_EVASION:
			// after evasion page, go to before page or landing page
			if beforePageID != nil || beforeProxyID != nil {
				if beforePageID != nil {
					pageID = beforePageID
					s.logger.Debugw("serving before landing page from evasion state",
						"pageID", pageID.String(),
					)
				} else {
					proxyID = beforeProxyID
					s.logger.Debugw("serving before landing Proxy from evasion state",
						"proxyID", proxyID.String(),
					)
				}
				currentPageType = data.PAGE_TYPE_BEFORE
				nextPageType = data.PAGE_TYPE_LANDING
			} else {
				if landingPageID != nil {
					pageID = landingPageID
					s.logger.Debugw("serving landing page from evasion state",
						"pageID", pageID.String(),
					)
				} else {
					proxyID = landingProxyID
					s.logger.Debugw("serving landing Proxy from evasion state",
						"proxyID", proxyID.String(),
					)
				}
				currentPageType = data.PAGE_TYPE_LANDING
				if afterPageID != nil || afterProxyID != nil {
					nextPageType = data.PAGE_TYPE_AFTER
				} else {
					nextPageType = data.PAGE_TYPE_DONE
				}
			}
		// special case for deny page access from evasion page
		case "deny":
			// serve the deny page if one is configured
			if denyPageID, err := campaign.DenyPageID.Get(); err == nil {
				err = s.renderDenyPage(c, domain, &denyPageID)
				if err != nil {
					return true, fmt.Errorf("failed to render deny page from evasion: %s", err)
				}
				return true, nil
			} else {
				// if no deny page configured, return 403
				c.String(http.StatusForbidden, "Access denied")
				c.Abort()
				return true, nil
			}
		// this is set when transitioning to the before page
		case data.PAGE_TYPE_BEFORE:
			if beforePageID != nil {
				pageID = beforePageID
				s.logger.Debugw("serving before landing page from state",
					"pageID", pageID.String(),
				)
			} else if beforeProxyID != nil {
				proxyID = beforeProxyID
				s.logger.Debugw("serving before landing Proxy from state",
					"proxyID", proxyID.String(),
				)
			} else if landingPageID != nil {
				pageID = landingPageID
				s.logger.Debugw("before stage no longer configured, falling back to landing page for before state",
					"pageID", pageID.String(),
				)
			} else {
				proxyID = landingProxyID
				s.logger.Debugw("before stage no longer configured, falling back to landing Proxy for before state",
					"proxyID", proxyID.String(),
				)
			}
			currentPageType = data.PAGE_TYPE_BEFORE
			nextPageType = data.PAGE_TYPE_LANDING
		// this is set if the previous page was a before page
		case data.PAGE_TYPE_LANDING:
			if landingPageID != nil {
				pageID = landingPageID
				s.logger.Debugw("serving landing page from state",
					"pageID", pageID.String(),
				)
			} else {
				proxyID = landingProxyID
				s.logger.Debugw("serving landing Proxy from state",
					"proxyID", proxyID.String(),
				)
			}
			currentPageType = data.PAGE_TYPE_LANDING
			if afterPageID != nil || afterProxyID != nil {
				nextPageType = data.PAGE_TYPE_AFTER
			} else {
				nextPageType = data.PAGE_TYPE_DONE // landing page is final page
			}
		// this is set if the previous page was a landing page
		case data.PAGE_TYPE_AFTER:
			if afterPageID != nil {
				pageID = afterPageID
				s.logger.Debugw("serving after landing page from state",
					"pageID", pageID.String(),
				)
			} else if afterProxyID != nil {
				proxyID = afterProxyID
				s.logger.Debugw("serving after landing Proxy from state",
					"proxyID", proxyID.String(),
				)
			} else if landingPageID != nil {
				pageID = landingPageID
				s.logger.Debugw("fallback to landing page for after state",
					"pageID", pageID.String(),
				)
			} else {
				proxyID = landingProxyID
				s.logger.Debugw("fallback to landing Proxy for after state",
					"proxyID", proxyID.String(),
				)
			}
			// next page after a after landing page, is the same page
			currentPageType = data.PAGE_TYPE_AFTER
			nextPageType = data.PAGE_TYPE_DONE
		case data.PAGE_TYPE_DONE:
			if afterPageID != nil {
				pageID = afterPageID
				s.logger.Debugw("serving after landing page for done state",
					"pageID", pageID.String(),
				)
			} else if afterProxyID != nil {
				proxyID = afterProxyID
				s.logger.Debugw("serving after landing Proxy for done state",
					"proxyID", proxyID.String(),
				)
			} else if landingPageID != nil {
				pageID = landingPageID
				s.logger.Debugw("fallback to landing page for done state",
					"pageID", pageID.String(),
				)
			} else {
				proxyID = landingProxyID
				s.logger.Debugw("fallback to landing Proxy for done state",
					"proxyID", proxyID.String(),
				)
			}
			currentPageType = data.PAGE_TYPE_DONE
			nextPageType = data.PAGE_TYPE_DONE
		}
	}
	// support POST, PUT, and PATCH methods for data submission
	isDataSubmission := c.Request.Method == http.MethodPost ||
		c.Request.Method == http.MethodPut ||
		c.Request.Method == http.MethodPatch

	// if this is a data submission request, then save the submitted data
	if isDataSubmission {
		submitDataEventID := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA]
		newEventID := uuid.New()
		campaignID := campaign.ID.MustGet()
		clientIP := vo.NewOptionalString64Must(utils.ExtractClientIP(c.Request, s.ipTrust))
		userAgent := vo.NewOptionalString255Must(utils.Substring(c.Request.UserAgent(), 0, MAX_USER_AGENT_SAVED))
		submittedData := vo.NewEmptyOptionalString1MB()

		// prepare submitted data for webhook
		var webhookData map[string]interface{}
		var rawData string

		// a send without a person link belongs to an anonymous program, which
		// never stores or forwards submitted data
		if ev.pseudonym == nil && campaign.SaveSubmittedData.MustGet() {
			// the submitted body is read into memory, so it is capped
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSubmitBody)

			// parse based on content type
			contentType := c.Request.Header.Get("Content-Type")
			mediaType, _, _ := mime.ParseMediaType(contentType)

			switch {
			case strings.Contains(mediaType, "application/json"):
				// handle json content type
				body, err := io.ReadAll(c.Request.Body)
				if err != nil {
					return true, fmt.Errorf("failed to read json request body: %s", err)
				}
				c.Request.Body.Close()

				rawData = string(body)

				// parse json for webhook
				webhookData = make(map[string]interface{})
				if err := json.Unmarshal(body, &webhookData); err != nil {
					s.logger.Warnw("failed to parse json for webhook", "error", err)
					// store raw data if json parsing fails
					webhookData = map[string]interface{}{
						"_raw": rawData,
					}
				}

			case strings.Contains(mediaType, "multipart/form-data"):
				// handle multipart form data
				err = c.Request.ParseMultipartForm(32 << 20) // 32 MB max
				if err != nil {
					return true, fmt.Errorf("failed to parse multipart form data: %s", err)
				}

				// encode multipart data
				if c.Request.MultipartForm != nil {
					values := url.Values{}
					for key, vals := range c.Request.MultipartForm.Value {
						for _, val := range vals {
							values.Add(key, val)
						}
					}
					// include file information and content in saved data
					for key, files := range c.Request.MultipartForm.File {
						for i, file := range files {
							prefix := key
							if len(files) > 1 {
								prefix = fmt.Sprintf("%s[%d]", key, i)
							}
							values.Add(prefix+"[filename]", file.Filename)
							values.Add(prefix+"[size]", fmt.Sprintf("%d", file.Size))
							values.Add(prefix+"[content_type]", file.Header.Get("Content-Type"))

							// read and encode file content
							f, err := file.Open()
							if err != nil {
								s.logger.Warnw("failed to open uploaded file", "filename", file.Filename, "error", err)
								continue
							}
							fileContent, err := io.ReadAll(f)
							f.Close()
							if err != nil {
								s.logger.Warnw("failed to read uploaded file", "filename", file.Filename, "error", err)
								continue
							}
							// encode file content as base64
							encodedContent := base64.StdEncoding.EncodeToString(fileContent)
							values.Add(prefix+"[content]", encodedContent)
						}
					}
					rawData = values.Encode()

					// convert to map for webhook
					webhookData = make(map[string]interface{})
					for key, vals := range c.Request.MultipartForm.Value {
						if len(vals) == 1 {
							webhookData[key] = vals[0]
						} else {
							webhookData[key] = vals
						}
					}
					// add file metadata and content for webhook
					fileData := make(map[string]interface{})
					for key, files := range c.Request.MultipartForm.File {
						fileList := make([]map[string]interface{}, 0, len(files))
						for _, file := range files {
							fileInfo := map[string]interface{}{
								"filename": file.Filename,
								"size":     file.Size,
							}
							if contentType := file.Header.Get("Content-Type"); contentType != "" {
								fileInfo["content_type"] = contentType
							}

							// read and encode file content
							f, err := file.Open()
							if err != nil {
								s.logger.Warnw("failed to open uploaded file for webhook", "filename", file.Filename, "error", err)
								fileList = append(fileList, fileInfo)
								continue
							}
							fileContent, err := io.ReadAll(f)
							f.Close()
							if err != nil {
								s.logger.Warnw("failed to read uploaded file for webhook", "filename", file.Filename, "error", err)
								fileList = append(fileList, fileInfo)
								continue
							}
							// encode file content as base64
							fileInfo["content"] = base64.StdEncoding.EncodeToString(fileContent)
							fileInfo["encoding"] = "base64"

							fileList = append(fileList, fileInfo)
						}
						if len(fileList) == 1 {
							fileData[key] = fileList[0]
						} else {
							fileData[key] = fileList
						}
					}
					if len(fileData) > 0 {
						webhookData["_files"] = fileData
					}
				}

			default:
				// handle url-encoded and other form data
				err = c.Request.ParseForm()
				if err != nil {
					return true, fmt.Errorf("failed to parse submitted form data: %s", err)
				}

				rawData = c.Request.PostForm.Encode()

				// convert form data to map for webhook
				webhookData = make(map[string]interface{})
				for key, values := range c.Request.PostForm {
					if len(values) == 1 {
						webhookData[key] = values[0]
					} else {
						webhookData[key] = values
					}
				}
			}

			submittedData, err = vo.NewOptionalString1MB(rawData)
			if err != nil {
				return true, fmt.Errorf("user submitted phishing data too large: %s", err)
			}
		}
		metadata := model.ExtractCampaignEventMetadata(c, campaign)
		event := &model.CampaignEvent{
			ID:          &newEventID,
			CampaignID:  &campaignID,
			RecipientID: ev.recipientRef(),
			IP:          clientIP,
			UserAgent:   userAgent,
			EventID:     submitDataEventID,
			Data:        submittedData,
			Metadata:    metadata,
		}
		ev.anonymize(c, event)
		err = s.repositories.Campaign.SaveEventIfOpen(c, event)
		if errors.Is(err, repository.ErrEventCampaignClosed) {
			// closed since the active check, answered as a closed campaign
			return false, nil
		}
		if err != nil {
			return true, fmt.Errorf("failed to save campaign event: %s", err)
		}
		// check and update if most notable event for recipient
		currentNotableEventID, _ := campaignRecipient.NotableEventID.Get()
		if cache.IsMoreNotableCampaignRecipientEventID(
			&currentNotableEventID,
			submitDataEventID,
		) {
			campaignRecipient.NotableEventID.Set(*submitDataEventID)
			err := s.repositories.CampaignRecipient.UpdateNotableEventByID(
				c,
				campaignRecipientIDPtr,
				submitDataEventID,
			)
			if err != nil {
				s.logger.Errorw(
					"failed to update notable event",
					"error", err,
					"campaignID", campaignID.String(),
				)
				return true, errs.Wrap(err)
			}
		}
		// handle webhooks
		err = ev.webhooks(data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA, webhookData)
		if err != nil {
			return true, fmt.Errorf("failed to handle webhooks: %s", err)
		}
	}
	// if redirect && data submission && final page
	if isDataSubmission {
		if redirectURL, err := cTemplate.AfterLandingPageRedirectURL.Get(); err == nil {
			if v := redirectURL.String(); len(v) > 0 {
				// if the current page is landing and there is no after, redirect
				if currentPageType == data.PAGE_TYPE_DONE {
					c.Redirect(http.StatusSeeOther, v)
					c.Abort()
					return true, nil
				}
			}
		}
	}

	// handle Proxy pages
	if proxyID != nil {
		// this is a Proxy page - redirect to the phishing domain
		proxy, err := s.repositories.Proxy.GetByID(
			c,
			proxyID,
			&repository.ProxyOption{},
		)
		if err != nil {
			return true, fmt.Errorf("failed to get Proxy page: %s", err)
		}

		startURL, err := proxy.StartURL.Get()
		if err != nil {
			return true, fmt.Errorf("Proxy page has no start URL: %s", err)
		}

		// parse proxy config to find the phishing domain
		proxyConfig, err := proxy.ProxyConfig.Get()
		if err != nil {
			return true, fmt.Errorf("Proxy page has no configuration: %s", err)
		}

		// parse proxy config as typed struct so rewrite_urls rules are accessible
		var parsedConfig service.ProxyServiceConfigYAML
		if err := yaml.Unmarshal([]byte(proxyConfig.String()), &parsedConfig); err != nil {
			return true, fmt.Errorf("invalid Proxy configuration YAML: %s", err)
		}

		// parse the start URL to get the target domain
		parsedStartURL, err := url.Parse(startURL.String())
		if err != nil {
			return true, fmt.Errorf("invalid proxy start URL: %s", err)
		}
		startDomain := parsedStartURL.Host

		// find the phishing domain mapping for the start URL domain
		phishingDomain := ""
		for originalHost, hostCfg := range parsedConfig.Hosts {
			if hostCfg == nil {
				continue
			}
			if originalHost == startDomain {
				phishingDomain = hostCfg.To
				break
			}
		}

		if phishingDomain == "" {
			return true, fmt.Errorf("no phishing domain mapping found for start URL domain: %s", startDomain)
		}

		// create synthetic message_read event for landing/before/after pages
		// this ensures that "emails read" stat is always >= "website visits" stat
		// only create if recipient doesn't already have a message_read event
		if currentPageType == data.PAGE_TYPE_LANDING ||
			currentPageType == data.PAGE_TYPE_BEFORE ||
			currentPageType == data.PAGE_TYPE_AFTER {

			messageReadEventID := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ]

			// check if recipient already has a message_read event for this campaign
			hasMessageRead, err := ev.hasEvent(c, messageReadEventID)
			if err != nil {
				s.logger.Errorw("failed to check for existing message read event",
					"error", err,
					"proxyID", proxyID.String(),
					"campaignID", campaignID.String(),
				)
				// continue anyway to attempt creating the event
			}

			// only create synthetic event if no message_read event exists
			if !hasMessageRead {
				syntheticReadEventID := uuid.New()
				clientIP := vo.NewOptionalString64Must(utils.ExtractClientIP(c.Request, s.ipTrust))
				userAgent := vo.NewOptionalString255Must(utils.Substring(c.Request.UserAgent(), 0, MAX_USER_AGENT_SAVED))
				syntheticData := vo.NewOptionalString1MBMust("synthetic_from_page_visit")

				metadata := model.ExtractCampaignEventMetadata(c, campaign)
				syntheticReadEvent := &model.CampaignEvent{
					ID:          &syntheticReadEventID,
					CampaignID:  &campaignID,
					RecipientID: ev.recipientRef(),
					IP:          clientIP,
					UserAgent:   userAgent,
					EventID:     messageReadEventID,
					Data:        syntheticData,
					Metadata:    metadata,
				}

				// save the synthetic message read event
				ev.anonymize(c, syntheticReadEvent)
				err = s.repositories.Campaign.SaveEventIfOpen(c, syntheticReadEvent)
				if errors.Is(err, repository.ErrEventCampaignClosed) {
					// closed since the active check, answered as a closed campaign
					return false, nil
				}
				if err != nil {
					s.logger.Errorw("failed to save synthetic message read event",
						"error", err,
						"proxyID", proxyID.String(),
						"pageType", currentPageType,
						"campaignID", campaignID.String(),
					)
					// continue anyway to save the page visit event
				} else {
					s.logger.Debugw("created synthetic message read event from page visit",
						"proxyID", proxyID.String(),
						"pageType", currentPageType,
					)
				}
			} else {
				s.logger.Debugw("skipping synthetic message read event - already exists",
					"proxyID", proxyID.String(),
					"pageType", currentPageType,
				)
			}
		}

		// save the event of Proxy page being accessed
		visitEventID := uuid.New()
		eventName := pageVisitEventName(currentPageType)
		eventID := cache.EventIDByName[eventName]
		clientIP := vo.NewOptionalString64Must(utils.ExtractClientIP(c.Request, s.ipTrust))
		userAgent := vo.NewOptionalString255Must(utils.Substring(c.Request.UserAgent(), 0, MAX_USER_AGENT_SAVED))
		metadata := model.ExtractCampaignEventMetadata(c, campaign)
		visitEvent := &model.CampaignEvent{
			ID:          &visitEventID,
			CampaignID:  &campaignID,
			RecipientID: ev.recipientRef(),
			IP:          clientIP,
			UserAgent:   userAgent,
			EventID:     eventID,
			Data:        vo.NewEmptyOptionalString1MB(),
			Metadata:    metadata,
		}

		// save the visit event unless it's the final page repeat
		if currentPageType != data.PAGE_TYPE_DONE {
			ev.anonymize(c, visitEvent)
			err = s.repositories.Campaign.SaveEventIfOpen(
				c,
				visitEvent,
			)
			if errors.Is(err, repository.ErrEventCampaignClosed) {
				// closed since the active check, answered as a closed campaign
				return false, nil
			}
			if err != nil {
				s.logger.Errorw("failed to save proxy visit event",
					"error", err,
					"proxyID", proxyID.String(),
				)
			}

			// check and update if most notable event for recipient
			currentNotableEventID, _ := campaignRecipient.NotableEventID.Get()
			if cache.IsMoreNotableCampaignRecipientEventID(
				&currentNotableEventID,
				eventID,
			) {
				campaignRecipient.NotableEventID.Set(*eventID)
				err := s.repositories.CampaignRecipient.UpdateNotableEventByID(
					c,
					campaignRecipientIDPtr,
					eventID,
				)
				if err != nil {
					s.logger.Errorw("failed to update notable event for proxy",
						"eventID", eventID.String(),
						"error", err,
						"campaignID", campaignID.String(),
					)
				}
			}
		}

		// handle webhooks for Proxy page visit
		if currentPageType != data.PAGE_TYPE_DONE {
			err = ev.webhooks(eventName, nil)
			if err != nil {
				s.logger.Errorw("failed to handle webhooks for Proxy page visit",
					"campaignID", campaignID.String(),
					"error", err,
				)
				return true, errs.Wrap(err)
			}
		}

		// record the training milestone once, on top of the raw page visit
		if err := s.emitTrainingMilestoneIfNeeded(
			c,
			campaign,
			campaignRecipient,
			campaignRecipientIDPtr,
			ev,
			currentPageType,
		); err != nil {
			return true, errs.Wrap(err)
		}

		// validate phishing domain format
		if strings.Contains(phishingDomain, "://") || strings.Contains(phishingDomain, "/") {
			return true, fmt.Errorf("invalid phishing domain format: %s", phishingDomain)
		}

		// validate that the phishing domain is configured as a proxy domain
		var phishingDomainRecord *database.Domain
		res := s.db.
			Select("id, name, type, proxy_id, proxy_target_domain").
			Where("name = ?", phishingDomain).
			First(&phishingDomainRecord)

		if res.RowsAffected == 0 {
			return true, fmt.Errorf("phishing domain '%s' is not configured in the system", phishingDomain)
		}

		if phishingDomainRecord.Type != "proxy" {
			return true, fmt.Errorf("phishing domain '%s' is not configured as proxy type", phishingDomain)
		}

		s.logger.Debugw("redirecting to Proxy phishing domain",
			"proxyID", proxyID.String(),
			"startURL", startURL.String(),
			"phishingDomain", phishingDomain,
			"currentPageType", currentPageType,
			"phishingDomainType", phishingDomainRecord.Type,
		)

		// build the redirect URL to the phishing domain with campaign recipient ID.
		// apply rewrite_urls rules so the victim sees the friendly path, not the real
		// start url path. query params from the start url are carried through but
		// remapped according to rule.Query so they match what checkAndApplyURLRewrite
		// expects when the request arrives at the proxy.
		urlParam := cTemplate.URLIdentifier.Name.MustGet()

		// collect rewrite_urls rules for the start domain, host-specific first, then global
		var rewriteRules []service.ProxyServiceURLRewriteRule
		if hostCfg, ok := parsedConfig.Hosts[startDomain]; ok && hostCfg != nil {
			rewriteRules = append(rewriteRules, hostCfg.RewriteURLs...)
		}
		if parsedConfig.Global != nil {
			rewriteRules = append(rewriteRules, parsedConfig.Global.RewriteURLs...)
		}

		// start from the start url path and query, then apply the first matching rule
		redirectPath := parsedStartURL.Path
		startQuery := url.Values{}
		if parsedStartURL.RawQuery != "" {
			startQuery, _ = url.ParseQuery(parsedStartURL.RawQuery)
		}

		for _, rule := range rewriteRules {
			pattern := strings.TrimPrefix(rule.Find, "^")
			pattern = strings.TrimSuffix(pattern, "$")
			re, reErr := regexp.Compile("^" + pattern)
			if reErr != nil {
				continue
			}
			if !re.MatchString(parsedStartURL.Path) {
				continue
			}

			// rewrite path to the friendly replacement
			redirectPath = rule.Replace

			// remap query param keys: find → replace
			if len(rule.Query) > 0 {
				remapped := url.Values{}
				for k, v := range startQuery {
					remapped[k] = v
				}
				for _, qRule := range rule.Query {
					if vals, exists := remapped[qRule.Find]; exists {
						delete(remapped, qRule.Find)
						remapped[qRule.Replace] = vals
					}
				}
				startQuery = remapped
			}

			// apply filter: keep only the listed query param names
			if len(rule.Filter) > 0 {
				allowed := make(map[string]struct{}, len(rule.Filter))
				for _, name := range rule.Filter {
					allowed[name] = struct{}{}
				}
				filtered := url.Values{}
				for k, v := range startQuery {
					if _, ok := allowed[k]; ok {
						filtered[k] = v
					}
				}
				startQuery = filtered
			}

			break
		}

		u := &url.URL{
			Scheme: "https",
			Host:   phishingDomain,
			Path:   redirectPath,
		}

		// merge start url query params (rewritten) with campaign params
		q := startQuery
		q.Set(urlParam, campaignRecipientID.String())
		if encryptedParam != "" {
			q.Set(stateParamKey, encryptedParam)
		}
		u.RawQuery = q.Encode()

		s.logger.Debugw("built proxy redirect URL",
			"redirectURL", u.String(),
			"phishingDomain", phishingDomain,
			"originalPath", parsedStartURL.Path,
		)

		// validate the final URL
		finalURL := u.String()
		if !strings.HasPrefix(finalURL, "https://") {
			return true, fmt.Errorf("invalid redirect URL scheme: %s", finalURL)
		}

		// the target URL holds the campaign recipient id, so it is logged at
		// debug only
		s.logger.Debugw("redirecting to proxy domain",
			"from", c.Request.Host+c.Request.URL.Path,
			"to", finalURL,
		)

		c.Redirect(http.StatusSeeOther, finalURL)
		c.Abort()
		return true, nil
	}

	// ensure we have a page ID if we're not handling a proxy
	if pageID == nil {
		return true, fmt.Errorf("no page or proxy configured for current step")
	}

	// fetch the regular page
	page, err := s.repositories.Page.GetByID(
		c,
		pageID,
		&repository.PageOption{},
	)
	if err != nil {
		return true, fmt.Errorf("failed to get landing page: %s", err)
	}

	// fetch the sender email to use for the template
	emailID := cTemplate.EmailID.MustGet()
	email, err := s.repositories.Email.GetByID(
		c,
		&emailID,
		&repository.EmailOption{},
	)
	if err != nil {
		return true, fmt.Errorf("failed to get email: %s", err)
	}
	encryptedParam, err = utils.Encrypt(nextPageType, secret)
	if err != nil {
		return true, fmt.Errorf("failed to encrypt next page type: %s", err)
	}
	urlPath := cTemplate.URLPath.MustGet().String()

	err = s.renderPageTemplate(
		c,
		domain,
		email,
		campaignRecipientIDPtr,
		recipient,
		page,
		cTemplate,
		encryptedParam,
		urlPath,
		campaign,
	)
	if err != nil {
		return true, fmt.Errorf("failed to render phishing page: %s", err)
	}

	// create synthetic message_read event for landing/before/after pages
	// this ensures that "emails read" stat is always >= "website visits" stat
	// only create if recipient doesn't already have a message_read event
	if currentPageType == data.PAGE_TYPE_LANDING ||
		currentPageType == data.PAGE_TYPE_BEFORE ||
		currentPageType == data.PAGE_TYPE_AFTER {

		messageReadEventID := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ]

		// check if recipient already has a message_read event for this campaign
		hasMessageRead, err := ev.hasEvent(c, messageReadEventID)
		if err != nil {
			s.logger.Errorw("failed to check for existing message read event",
				"error", err,
				"campaignID", campaignID.String(),
			)
			// continue anyway to attempt creating the event
		}

		// only create synthetic event if no message_read event exists
		if !hasMessageRead {
			syntheticReadEventID := uuid.New()
			clientIP := vo.NewOptionalString64Must(utils.ExtractClientIP(c.Request, s.ipTrust))
			userAgent := vo.NewOptionalString255Must(utils.Substring(c.Request.UserAgent(), 0, MAX_USER_AGENT_SAVED))
			syntheticData := vo.NewOptionalString1MBMust("synthetic_from_page_visit")

			metadata := model.ExtractCampaignEventMetadata(c, campaign)
			syntheticReadEvent := &model.CampaignEvent{
				ID:          &syntheticReadEventID,
				CampaignID:  &campaignID,
				RecipientID: ev.recipientRef(),
				IP:          clientIP,
				UserAgent:   userAgent,
				EventID:     messageReadEventID,
				Data:        syntheticData,
				Metadata:    metadata,
			}

			// save the synthetic message read event
			ev.anonymize(c, syntheticReadEvent)
			err = s.repositories.Campaign.SaveEventIfOpen(c, syntheticReadEvent)
			if errors.Is(err, repository.ErrEventCampaignClosed) {
				// closed since the active check, answered as a closed campaign
				return false, nil
			}
			if err != nil {
				s.logger.Errorw("failed to save synthetic message read event",
					"error", err,
					"pageType", currentPageType,
					"campaignID", campaignID.String(),
				)
				// continue anyway to save the page visit event
			} else {
				s.logger.Debugw("created synthetic message read event from page visit",
					"campaignRecipientID", campaignRecipientID.String(),
					"pageType", currentPageType,
				)
			}
		} else {
			s.logger.Debugw("skipping synthetic message read event - already exists",
				"campaignRecipientID", campaignRecipientID.String(),
				"pageType", currentPageType,
			)
		}
	}

	// save the event of page has been visited
	eventName := pageVisitEventName(currentPageType)

	campaignEventID := cache.EventIDByName[eventName]
	eventID := uuid.New()
	clientIP := vo.NewOptionalString64Must(utils.ExtractClientIP(c.Request, s.ipTrust))
	userAgent := vo.NewOptionalString255Must(utils.Substring(c.Request.UserAgent(), 0, MAX_USER_AGENT_SAVED))
	metadata := model.ExtractCampaignEventMetadata(c, campaign)
	event := &model.CampaignEvent{
		ID:          &eventID,
		CampaignID:  &campaignID,
		RecipientID: ev.recipientRef(),
		IP:          clientIP,
		UserAgent:   userAgent,
		EventID:     campaignEventID,
		Data:        vo.NewEmptyOptionalString1MB(),
		Metadata:    metadata,
	}
	// only log the page visit if it is not after the final page
	if currentPageType != data.PAGE_TYPE_DONE {
		ev.anonymize(c, event)
		err = s.repositories.Campaign.SaveEventIfOpen(
			c,
			event,
		)
		if errors.Is(err, repository.ErrEventCampaignClosed) {
			// closed since the active check, answered as a closed campaign
			return false, nil
		}
		if err != nil {
			return true, fmt.Errorf("failed to save campaign event: %s", err)
		}
	}
	// check and update if most notable event for recipient
	currentNotableEventID, _ := campaignRecipient.NotableEventID.Get()
	if cache.IsMoreNotableCampaignRecipientEventID(
		&currentNotableEventID,
		campaignEventID,
	) {
		campaignRecipient.NotableEventID.Set(*campaignEventID)
		err := s.repositories.CampaignRecipient.UpdateNotableEventByID(
			c,
			campaignRecipientIDPtr,
			campaignEventID,
		)
		if err != nil {
			s.logger.Errorw("failed to update notable event",
				"eventID", campaignEventID.String(),
				"error", err,
				"campaignID", campaignID.String(),
			)
			return true, errs.Wrap(err)
		}
	}
	// handle webhooks
	// do not notify on visiting the page done as it is a repeat of the flow
	if currentPageType != data.PAGE_TYPE_DONE {
		err = ev.webhooks(eventName, nil)
		if err != nil {
			return true, fmt.Errorf("failed to handle webhooks: %s", err)
		}
	}

	// record the training milestone once, on top of the raw page visit
	if err := s.emitTrainingMilestoneIfNeeded(
		c,
		campaign,
		campaignRecipient,
		campaignRecipientIDPtr,
		ev,
		currentPageType,
	); err != nil {
		return true, errs.Wrap(err)
	}

	return true, nil
}

func (s *Server) renderDenyPage(
	c *gin.Context,
	domain *database.Domain,
	pageID *uuid.UUID,
) error {
	ctx := c.Request.Context()
	page, err := s.repositories.Page.GetByID(
		ctx,
		pageID,
		&repository.PageOption{},
	)
	if err != nil {
		return fmt.Errorf("failed to get deny page: %s", err)
	}

	// get campaign recipient - there MUST be one if we're rendering a deny page
	campaignRecipient, _, err := server.GetCampaignRecipientFromURLParams(
		ctx,
		c.Request,
		s.repositories.Identifier,
		s.repositories.CampaignRecipient,
		domain,
		true,
	)
	if err != nil {
		return fmt.Errorf("failed to get campaign recipient for deny page: %s", err)
	}
	if campaignRecipient == nil {
		return fmt.Errorf("campaign recipient is nil")
	}

	// get campaign with nil check
	campaignID, err := campaignRecipient.CampaignID.Get()
	if err != nil {
		return fmt.Errorf("campaign recipient has no campaign ID: %s", err)
	}
	campaign, err := s.repositories.Campaign.GetByID(ctx, &campaignID, &repository.CampaignOption{})
	if err != nil {
		return fmt.Errorf("failed to get campaign: %s", err)
	}
	if campaign == nil {
		return fmt.Errorf("campaign is nil")
	}

	// get the recipient, an unlinked send of an anonymous program has none
	recipient, ev, ok := s.sendPerson(ctx, campaign, campaignID, campaignRecipient)
	if !ok {
		return fmt.Errorf("campaign recipient has no recipient ID")
	}
	recipientID := ev.recipientID
	if ev.pseudonym == nil {
		recipient, err = s.repositories.Recipient.GetByID(ctx, &recipientID, &repository.RecipientOption{})
		if err != nil {
			return fmt.Errorf("failed to get recipient: %s", err)
		}
		if recipient == nil {
			return fmt.Errorf("recipient is nil")
		}
	}
	// a deny page that drives a live session against the real person is not
	// served for a send that lost its person link, the clean expired page is
	// served instead, the same as for the other pages
	if ev.pseudonym != nil && pageUsesLiveRecipientFuncs(page) {
		s.serveExpiredPage(c)
		return nil
	}

	// get campaign template with email and nil check
	templateID, err := campaignRecipient.EffectiveTemplateID(campaign)
	if err != nil {
		return fmt.Errorf("campaign has no template ID: %s", err)
	}
	// the email of the language stamped on the recipient
	cTemplate, err := s.repositories.CampaignTemplate.GetByIDForLanguage(
		ctx,
		&templateID,
		campaignRecipient.StampedLanguage(),
		&repository.CampaignTemplateOption{
			WithEmail:      true,
			WithIdentifier: true,
		},
	)
	if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, repository.ErrTemplateLanguageUnavailable) {
		// the recipient's template or its language was deleted, so there is
		// nothing to render
		c.AbortWithStatus(http.StatusNotFound)
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to get campaign template: %s", err)
	}
	if cTemplate == nil {
		return fmt.Errorf("campaign template is nil")
	}

	// get email with nil check
	emailID, err := cTemplate.EmailID.Get()
	if err != nil {
		return fmt.Errorf("campaign template has no email ID: %s", err)
	}
	email, err := s.repositories.Email.GetByID(ctx, &emailID, &repository.EmailOption{})
	if err != nil {
		return fmt.Errorf("failed to get email: %s", err)
	}
	if email == nil {
		return fmt.Errorf("email is nil")
	}

	// get campaign recipient ID with nil check
	campaignRecipientID, err := campaignRecipient.ID.Get()
	if err != nil {
		return fmt.Errorf("campaign recipient has no ID: %s", err)
	}

	// get campaign's company context
	var campaignCompanyID *uuid.UUID
	if campaign.CompanyID.IsSpecified() && !campaign.CompanyID.IsNull() {
		companyID := campaign.CompanyID.MustGet()
		campaignCompanyID = &companyID
	}

	// render with full template context
	buf, err := s.services.Template.CreatePhishingPageWithCampaign(
		ctx,
		domain,
		email,
		&campaignRecipientID,
		recipient,
		page.Content.MustGet().String(),
		cTemplate,
		"", // no state parameter for deny pages
		c.Request.URL.Path,
		campaign,
		campaignCompanyID,
	)
	if err != nil {
		return fmt.Errorf("failed to render deny page template: %s", err)
	}

	c.Data(http.StatusOK, "text/html; charset=utf-8", buf.Bytes())
	c.Abort()

	// log deny page visited event
	denyPageVisitEventID := uuid.New()
	eventID := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_DENY_PAGE_VISITED]
	clientIP := vo.NewOptionalString64Must(utils.ExtractClientIP(c.Request, s.ipTrust))
	userAgent := vo.NewOptionalString255Must(utils.Substring(c.Request.UserAgent(), 0, MAX_USER_AGENT_SAVED))
	metadata := model.ExtractCampaignEventMetadata(c, campaign)
	event := &model.CampaignEvent{
		ID:          &denyPageVisitEventID,
		CampaignID:  &campaignID,
		RecipientID: ev.recipientRef(),
		IP:          clientIP,
		UserAgent:   userAgent,
		EventID:     eventID,
		Data:        vo.NewEmptyOptionalString1MB(),
		Metadata:    metadata,
	}

	ev.anonymize(c, event)
	err = s.repositories.Campaign.SaveEventIfOpen(c, event)
	if errors.Is(err, repository.ErrEventCampaignClosed) {
		// the campaign closed since the request began, no notable event or
		// webhook follows
		return nil
	}
	if err != nil {
		s.logger.Errorw("failed to save deny page visit event",
			"error", err,
			"campaignID", campaignID.String(),
		)
	}

	// check and update if most notable event for recipient
	currentNotableEventID, _ := campaignRecipient.NotableEventID.Get()
	if cache.IsMoreNotableCampaignRecipientEventID(&currentNotableEventID, eventID) {
		campaignRecipient.NotableEventID.Set(*eventID)
		err := s.repositories.CampaignRecipient.UpdateNotableEventByID(c, &campaignRecipientID, eventID)
		if err != nil {
			s.logger.Errorw("failed to update campaign recipient notable event",
				"error", err,
				"campaignID", campaignID.String(),
			)
		}
	}

	// safely log with nil checks
	pageName := "unknown"
	if pageNameVal, err := page.Name.Get(); err == nil {
		pageName = pageNameVal.String()
	}
	pageIDStr := "unknown"
	if pageIDVal, err := page.ID.Get(); err == nil {
		pageIDStr = pageIDVal.String()
	}
	logFields := denyPageLogFields(campaign, recipient, pageName, pageIDStr)

	// handle webhooks for deny page visit
	err = ev.webhooks(data.EVENT_CAMPAIGN_RECIPIENT_DENY_PAGE_VISITED, nil)
	if err != nil {
		s.logger.Errorw("failed to handle webhooks for deny page visit",
			"campaignID", campaignID.String(),
			"error", err,
		)
		// not returning error as we don't want to block page rendering
	}

	s.logger.Debugw("rendered deny page", logFields...)
	return nil
}

// denyPageLogFields returns the fields of the debug log of a deny page
// visit. The recipient is named only when the campaign is known not to be
// anonymous, an unknown flag leaves it out.
func denyPageLogFields(campaign *model.Campaign, recipient *model.Recipient, pageName, pageID string) []any {
	fields := []any{"pageName", pageName, "pageID", pageID}
	if campaign == nil || recipient == nil {
		return fields
	}
	if isAnon, err := campaign.IsAnonymous.Get(); err != nil || isAnon {
		return fields
	}
	email := "unknown"
	if v, err := recipient.Email.Get(); err == nil {
		email = v.String()
	}
	return append(fields, "recipientEmail", email)
}

// setJA4 puts the TLS fingerprint the server took from the connection of the
// request in the internal header and the gin context. The header is internal,
// so one the client sent is removed first and is never used. A request with
// no known fingerprint has none. It returns the fingerprint that was set. It
// logs nothing, the path of a victim remote browser route names the send.
func (s *Server) setJA4(c *gin.Context) string {
	c.Request.Header.Del(middleware.HeaderJA4)
	cacheEntry, ok := s.ja4Middleware.ConnectionFingerprints.Load(c.Request.RemoteAddr)
	if !ok {
		return ""
	}
	entry, ok := cacheEntry.(*middleware.FingerprintEntry)
	if !ok {
		return ""
	}
	entry.LastAccess = time.Now()
	c.Request.Header.Set(middleware.HeaderJA4, entry.Fingerprint)
	c.Set(middleware.ContextKeyJA4, entry.Fingerprint)
	return entry.Fingerprint
}

// setVictimJA4 is setJA4 as a route handler, for the victim remote browser
// routes that do not pass Handler
func (s *Server) setVictimJA4(c *gin.Context) {
	s.setJA4(c)
}

// AssignRoutes assigns the routes to the server
func (s *Server) AssignRoutes(r *gin.Engine) {
	// victim-facing remote browser WS endpoint - lives on the phishing engine (r), not
	// the admin engine, because it is served to the victim's browser. s.Handler has an
	// explicit prefix check that calls c.Next() for this path so the catch-all proxy
	// logic does not swallow the request before Gin can dispatch to ServeVictim.
	// These routes do not pass s.Handler, so the fingerprint is set here.
	r.GET("/"+s.remoteBrowserWSPath+"/:crID/:rbID", s.setVictimJA4, s.controllers.RemoteBrowser.ServeVictim)
	// HTTP polling fallback for the victim transport, used when the WebSocket
	// upgrade is blocked (for example by a proxy that strips the Upgrade header).
	// GET drains buffered messages, POST delivers client messages. Same seeded
	// path and same crID identity as the WebSocket route.
	r.GET("/"+s.remoteBrowserWSPath+"/:crID/:rbID/poll", s.setVictimJA4, s.controllers.RemoteBrowser.PollVictimRecv)
	r.POST("/"+s.remoteBrowserWSPath+"/:crID/:rbID/poll", s.setVictimJA4, s.controllers.RemoteBrowser.PollVictimSend)

	// SCIM v2 provisioning endpoints. They live on the phishing engine (not the
	// admin engine) so the admin port need not be publicly exposed. Each route is
	// gated to the single configured global SCIM domain (scimHostGate) and rate
	// limited per company (scimRateLimiter). Registered before r.Use(s.Handler)
	// so the phishing catch-all does not swallow them; bearer-token auth happens
	// in the controller.
	scimRateLimiter := middleware.NewScimRateLimiterMiddleware(20, 40)
	gate := s.scimHostGate
	r.GET(ROUTE_SCIM_V2_SERVICE_PROVIDER_CONFIG, gate, scimRateLimiter, s.controllers.Scim.ServiceProviderConfig)
	r.GET(ROUTE_SCIM_V2_RESOURCE_TYPES, gate, scimRateLimiter, s.controllers.Scim.ResourceTypes)
	r.GET(ROUTE_SCIM_V2_SCHEMAS, gate, scimRateLimiter, s.controllers.Scim.Schemas)
	r.GET(ROUTE_SCIM_V2_SCHEMA_ID, gate, scimRateLimiter, s.controllers.Scim.GetSchema)
	r.GET(ROUTE_SCIM_V2_RESOURCE_TYPE_ID, gate, scimRateLimiter, s.controllers.Scim.GetResourceType)
	r.GET(ROUTE_SCIM_V2_USERS, gate, scimRateLimiter, s.controllers.Scim.ListUsers)
	r.POST(ROUTE_SCIM_V2_USERS, gate, scimRateLimiter, s.controllers.Scim.CreateUser)
	r.GET(ROUTE_SCIM_V2_USER_ID, gate, scimRateLimiter, s.controllers.Scim.GetUser)
	r.PUT(ROUTE_SCIM_V2_USER_ID, gate, scimRateLimiter, s.controllers.Scim.ReplaceUser)
	r.PATCH(ROUTE_SCIM_V2_USER_ID, gate, scimRateLimiter, s.controllers.Scim.PatchUser)
	r.DELETE(ROUTE_SCIM_V2_USER_ID, gate, scimRateLimiter, s.controllers.Scim.DeleteUser)
	r.GET(ROUTE_SCIM_V2_GROUPS, gate, scimRateLimiter, s.controllers.Scim.ListGroups)
	r.POST(ROUTE_SCIM_V2_GROUPS, gate, scimRateLimiter, s.controllers.Scim.CreateGroup)
	r.GET(ROUTE_SCIM_V2_GROUP_ID, gate, scimRateLimiter, s.controllers.Scim.GetGroup)
	r.PUT(ROUTE_SCIM_V2_GROUP_ID, gate, scimRateLimiter, s.controllers.Scim.ReplaceGroup)
	r.PATCH(ROUTE_SCIM_V2_GROUP_ID, gate, scimRateLimiter, s.controllers.Scim.PatchGroup)
	r.DELETE(ROUTE_SCIM_V2_GROUP_ID, gate, scimRateLimiter, s.controllers.Scim.DeleteGroup)

	r.Use(s.Handler)
	r.NoRoute(s.handlerNotFound)
}

// scimPathPrefix is the URL prefix for SCIM v2 provisioning endpoints.
const scimPathPrefix = "/api/v1/scim/v2/"

// scimHostGate allows a SCIM request through only when it arrives on the single
// configured global SCIM domain. Any other host, or no configured domain, is
// served the normal not-found response so the endpoint's existence is not
// revealed. Bearer-token auth is enforced afterwards in the controller.
func (s *Server) scimHostGate(c *gin.Context) {
	configured, err := s.services.Option.GetScimDomainInternal(c.Request.Context())
	if err != nil || configured == "" {
		s.handlerNotFound(c)
		c.Abort()
		return
	}
	host, err := s.getHostOnly(c.Request.Host)
	if err != nil || !strings.EqualFold(host, configured) {
		s.handlerNotFound(c)
		c.Abort()
		return
	}
	c.Next()
}

// getProxyCookieValue extracts proxy cookie value from gin context
func (s *Server) getProxyCookieValue(c *gin.Context) string {
	cookieName := s.proxyServer.GetCookieName()
	if cookieValue, err := c.Cookie(cookieName); err == nil {
		return cookieValue
	}
	return ""
}

// httpHandler is the handler of the plain HTTP server. ACME HTTP-01 requests
// for a pending challenge are answered first, before any host or portal logic.
// Every other request goes on to the normal handler unchanged.
func (s *Server) httpHandler(r *gin.Engine) http.Handler {
	next := s.handlerFor(r, false)
	if s.certMagicConfig == nil {
		return next
	}
	issuer := certmagic.NewACMEIssuer(s.certMagicConfig, certmagic.DefaultACME)
	return issuer.HTTPChallengeHandler(next)
}

func (s *Server) StartHTTP(
	r *gin.Engine,
	conf *config.Config,
) (chan server.StartupMessage, net.Listener, error) {
	addr := conf.PhishingHTTPNetAddress()
	ln, err := net.Listen(
		"tcp",
		addr,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to listen on %s due to: %s", addr, err)
	}
	s.HTTPServer = s.defaultServer(s.httpHandler(r), false)

	go func() {
		s.logger.Debugw("starting phishing HTTP server",
			"address", addr,
		)
		err := s.HTTPServer.Serve(ln)
		if err != nil && err != http.ErrServerClosed {
			s.logger.Fatalw("failed to start phishing HTTP server",
				"error", err,
			)
		}
	}()
	// start a routine to test the connection
	startupMessage := s.testTCPConnection("HTTP phishing server", addr)
	return startupMessage, ln, nil
}

// StartHTTPS starts the server and returns a signal channel
func (s *Server) StartHTTPS(
	r *gin.Engine,
	conf *config.Config,
) (chan server.StartupMessage, net.Listener, error) {
	addr := conf.PhishingHTTPSNetAddress()
	// create supplied cert path if it does not exist
	err := os.MkdirAll(s.ownManagedTLSCertPath, 0750)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create supplied certs path %s: %s", s.ownManagedTLSCertPath, err)
	}
	// cache all own supplied certs
	folders, err := os.ReadDir(s.ownManagedTLSCertPath)
	if err != nil {
		s.logger.Warnw("failed to read supplied certs folder",
			"path", s.ownManagedTLSCertPath,
			"error", err,
		)
	}
	for _, folder := range folders {
		if !folder.IsDir() {
			continue
		}
		// get the folder path
		folderPath := filepath.Join(s.ownManagedTLSCertPath, folder.Name())
		// find .pem and .key files
		certFile := filepath.Join(folderPath, "cert.pem")
		keyFile := filepath.Join(folderPath, "cert.key")
		// check if both files exist
		_, err := os.Stat(certFile)
		if err != nil {
			s.logger.Warnw("certificate file missing",
				"folder", folder.Name(),
				"error", err,
			)
			continue
		}
		_, err = os.Stat(keyFile)
		if err != nil {
			s.logger.Warnw("certificate key file missing",
				"folder", folder.Name(),
				"error", err,
			)
			continue
		}
		hash, err := s.certMagicConfig.CacheUnmanagedCertificatePEMFile(
			context.Background(),
			certFile,
			keyFile,
			[]string{},
		)
		if err != nil {
			s.logger.Warnw("failed to cache certificate",
				"folder", folder.Name(),
				"error", err,
			)
			continue
		}
		s.logger.Debugw("cached certificate",
			"folder", folder.Name(),
			"hash", hash,
		)
	}
	// setup TLS config
	tlsConf := s.certMagicConfig.TLSConfig()
	tlsConf.NextProtos = append([]string{"h2"}, tlsConf.NextProtos...)

	// configure ja4 middleware for tls fingerprinting
	if s.ja4Middleware != nil {
		tlsConf.GetConfigForClient = s.ja4Middleware.GetConfigForClient
	}
	// setup gin
	ln, err := tls.Listen(
		"tcp",
		addr,
		tlsConf,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to listen on %s due to: %s", ln.Addr().String(), err)
	}
	s.HTTPSServer = s.defaultServer(s.handlerFor(r, true), true)

	// register ja4 connection state callback for cleanup
	if s.ja4Middleware != nil {
		s.HTTPSServer.ConnState = s.ja4Middleware.ConnStateCallback
	}
	// start server
	go func() {
		s.logger.Debugw("starting phishing HTTPS server",
			"address", addr,
		)
		err := s.HTTPSServer.Serve(ln)

		if err != nil && err != http.ErrServerClosed {
			s.logger.Fatalw("failed to start phishing HTTPS server",
				"error", err,
			)
		}
	}()
	// start a routine to test the connection
	startupMessage := s.testTCPConnection("HTTPS phishing server", addr)
	return startupMessage, ln, nil
}

// renderPageTempate renders a page template
func (s *Server) renderPageTemplate(
	c *gin.Context,
	domain *database.Domain,
	email *model.Email,
	campaignRecipientID *uuid.UUID,
	recipient *model.Recipient,
	page *model.Page,
	campaignTemplate *model.CampaignTemplate,
	stateParam string,
	urlPath string,
	campaign *model.Campaign,
) error {
	content, err := page.Content.Get()
	if err != nil {
		return fmt.Errorf("no page content set to render: %s", err)
	}

	// get campaign's company context
	var campaignCompanyID *uuid.UUID
	if campaign.CompanyID.IsSpecified() && !campaign.CompanyID.IsNull() {
		companyID := campaign.CompanyID.MustGet()
		campaignCompanyID = &companyID
	}

	// extract recipient id for device code phishing support
	var recipientIDPtr *uuid.UUID
	if recipient != nil {
		if rid, ridErr := recipient.ID.Get(); ridErr == nil {
			recipientIDPtr = &rid
		}
	}

	phishingPage, err := s.services.Template.CreatePhishingPageWithCampaignAndRecipient(
		c.Request.Context(),
		domain,
		email,
		campaignRecipientID,
		recipientIDPtr,
		recipient,
		content.String(),
		campaignTemplate,
		stateParam,
		urlPath,
		campaign,
		campaignCompanyID,
	)
	if err != nil {
		return fmt.Errorf("failed to create phishing page: %s", err)
	}

	// apply obfuscation if enabled
	pageContent := phishingPage.Bytes()
	if campaign != nil {
		if obfuscate, err := campaign.Obfuscate.Get(); err == nil && obfuscate {
			s.logger.Debugw("obfuscating page", "campaignID", campaign.ID.MustGet().String(), "pageID", page.ID.MustGet().String())
			// get obfuscation template from database
			obfuscationTemplate, err := s.services.Option.GetObfuscationTemplate(c.Request.Context())
			if err != nil {
				s.logger.Errorw("failed to get obfuscation template", "error", err)
			} else {
				obfuscated, err := utils.ObfuscateHTML(string(pageContent), utils.DefaultObfuscationConfig(), obfuscationTemplate, service.TemplateFuncs())
				if err != nil {
					s.logger.Errorw("failed to obfuscate page", "error", err)
				} else {
					s.logger.Debugw("page obfuscated successfully", "originalSize", len(pageContent), "obfuscatedSize", len(obfuscated))
					pageContent = []byte(obfuscated)
				}
			}
		} else {
			s.logger.Debugw("page obfuscation skipped", "obfuscateErr", err, "obfuscateValue", obfuscate, "pageID", page.ID.MustGet().String())
		}
	}

	c.Data(http.StatusOK, "text/html; charset=utf-8", pageContent)
	c.Abort()
	s.logger.Debugw("served phishing page",
		"pageID", page.ID.MustGet().String(),
		"pageName", page.Name.MustGet().String(),
	)
	return nil
}

func (s *Server) checkIPFilter(
	ctx *gin.Context,
	ip string,
	campaign *model.Campaign,
	domain *database.Domain,
	campaignID *uuid.UUID,
) (bool, error) {
	// get the ja4 fingerprint, country code and ASNs of the visitor
	visitor := s.newFilterVisitor(ctx, ip)
	ja4 := visitor.JA4
	countryCode := visitor.Country
	asns := visitor.ASNs
	s.logger.Debugw("checking geo ip",
		"ip", ip,
		"country", countryCode,
		"asns", asns,
	)

	allowDenyLEntries, err := s.repositories.Campaign.GetAllDenyByCampaignID(ctx, campaignID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		s.logger.Debugw("failed to get deny list for campaign",
			"campaignID", campaignID.String(),
			"error", err,
		)
		return false, fmt.Errorf("failed to get deny list for campaign: %s", err)
	}
	if len(allowDenyLEntries) == 0 {
		return false, nil
	}
	allowed, decidedBy, err := model.EvaluateFilters(allowDenyLEntries, visitor)
	if err != nil {
		// a broken filter blocks the visitor rather than letting it through
		s.logger.Errorw("failed to evaluate filters, blocking visitor",
			"campaignID", campaignID.String(),
			"error", err,
		)
		allowed = false
	}
	if decidedBy != nil {
		s.logger.Debugw("filter decided visit",
			"allowed", allowed,
			"list name", decidedBy.Name.MustGet().String(),
			"list id", decidedBy.ID.MustGet().String(),
		)
	}
	if !allowed {
		s.logger.Debugw("IP, JA4, country, or headers is not allowed",
			"ip", ip,
			"ja4", ja4,
			"country", countryCode,
		)
		if denyPageID, err := campaign.DenyPageID.Get(); err == nil {
			err = s.renderDenyPage(ctx, domain, &denyPageID)
			if err != nil {
				return true, fmt.Errorf("failed to render deny page: %s", err)
			}
			return true, nil
		}
		ctx.AbortWithStatus(http.StatusNotFound)
		return true, nil
	}
	return false, nil
}
