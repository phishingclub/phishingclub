package app

import (
	"context"
	"crypto/tls"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/caddyserver/certmagic"
	"github.com/gin-gonic/gin"
	"github.com/phishingclub/phishingclub/acme"
	"github.com/phishingclub/phishingclub/build"
	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/frontend"
	"github.com/phishingclub/phishingclub/server"
	"go.uber.org/zap"
)

const (
	// health
	ROUTE_V1_HEALTH = "/api/v1/healthz"
	ROUTE_V1_LIVE   = "/api/v1/livez"
	ROUTE_V1_READY  = "/api/v1/readyz"
	// application
	ROUTE_V1_FEATURE                 = "/api/v1/features"
	ROUTE_V1_UPDATE_AVAILABLE        = "/api/v1/update/available"
	ROUTE_V1_UPDATE_AVAILABLE_CACHED = "/api/v1/update/available/cached"
	ROUTE_V1_UPDATE                  = "/api/v1/update"
	// backup
	ROUTE_V1_BACKUP_CREATE   = "/api/v1/backup/create"
	ROUTE_V1_BACKUP_LIST     = "/api/v1/backup/list"
	ROUTE_V1_BACKUP_DOWNLOAD = "/api/v1/backup/download/:filename"
	ROUTE_V1_BACKUP_CLEAR    = "/api/v1/backup/clear"
	// user
	ROUTE_V1_USER        = "/api/v1/user"
	ROUTE_V1_USER_ID     = "/api/v1/user/:id"
	ROUTE_V1_USER_LOGIN  = "/api/v1/user/login"
	ROUTE_V1_USER_LOGOUT = "/api/v1/user/logout"
	// #nosec
	ROUTE_V1_USER_PASSWORD            = "/api/v1/user/password"
	ROUTE_V1_USER_USERNAME            = "/api/v1/user/username"
	ROUTE_V1_USER_FULLNAME            = "/api/v1/user/fullname"
	ROUTE_V1_USER_EMAIL               = "/api/v1/user/email"
	ROUTE_V1_USER_SESSIONS            = "/api/v1/user/sessions"
	ROUTE_V1_USER_SESSIONS_INVALIDATE = "/api/v1/user/sessions/invalidate"
	ROUTE_V1_USER_API                 = "/api/v1/user/api"
	// sso
	// the config upsert and the enabled status are provider neutral, they serve
	// both Entra ID and generic OIDC
	ROUTE_V1_SSO                   = "/api/v1/sso"
	ROUTE_V1_SSO_ENABLED           = "/api/v1/sso/enabled"
	ROUTE_V1_SSO_ENTRA_ID_LOGIN    = "/api/v1/sso/entra-id/login"
	ROUTE_V1_SSO_ENTRA_ID_CALLBACK = "/api/v1/sso/entra-id/auth"
	ROUTE_V1_SSO_OIDC_LOGIN        = "/api/v1/sso/oidc/login"
	ROUTE_V1_SSO_OIDC_CALLBACK     = "/api/v1/sso/oidc/auth"
	// mfa
	ROUTE_V1_USER_MFA_TOTP_SETUP        = "/api/v1/user/mfa/totp/setup"
	ROUTE_V1_USER_MFA_TOTP_SETUP_VERIFY = "/api/v1/user/mfa/totp/setup/verify"
	ROUTE_V1_USER_MFA_TOTP_VERIFY       = "/api/v1/user/mfa/totp/verify"
	ROUTE_V1_USER_MFA_TOTP              = "/api/v1/user/mfa/totp"
	ROUTE_V1_USER_MFA_PASSKEY           = "/api/v1/user/mfa/passkey"
	ROUTE_V1_USER_MFA_PASSKEY_REGISTER  = "/api/v1/user/mfa/passkey/register"
	ROUTE_V1_USER_MFA_PASSKEY_VERIFY    = "/api/v1/user/mfa/passkey/register/verify"
	ROUTE_V1_USER_MFA_PASSKEY_REMOVE    = "/api/v1/user/mfa/passkey/:id/remove"
	ROUTE_V1_QR_FROM_TOTP               = "/api/v1/qr/totp"
	ROUTE_V1_QR_URL_TO_HTML             = "/api/v1/qr/html"
	ROUTE_V1_PREVIEW                    = "/api/v1/preview"
	ROUTE_V1_PREVIEW_PACKAGE            = "/api/v1/preview/package"
	// session
	ROUTE_V1_SESSION_ID   = "/api/v1/session/:id"
	ROUTE_V1_SESSION_PING = "/api/v1/session/ping"
	// company
	ROUTE_V1_COMPANY                   = "/api/v1/company"
	ROUTE_V1_COMPANY_ID                = "/api/v1/company/:id"
	ROUTE_V1_COMPANY_ID_EXPORT         = "/api/v1/company/:id/export"
	ROUTE_V1_COMPANY_ID_EXPORT_SHARED  = "/api/v1/company/shared/export"
	ROUTE_V1_COMPANY_SCIM              = "/api/v1/company/scim/:companyID"
	ROUTE_V1_COMPANY_SCIM_TOKEN        = "/api/v1/company/scim/:companyID/token"
	ROUTE_V1_COMPANY_SCIM_PRUNE        = "/api/v1/company/scim/:companyID/prune"
	ROUTE_V1_COMPANY_SCIM_RESTORE      = "/api/v1/company/scim/:companyID/restore"
	ROUTE_V1_COMPANY_REPORT_CONFIG     = "/api/v1/company/report-config/:companyID"
	ROUTE_V1_COMPANY_REPORT_CONFIG_LOG = "/api/v1/company/report-config/:companyID/log"
	ROUTE_V1_REPORT_CONFIG_GLOBAL      = "/api/v1/report-config"
	ROUTE_V1_REPORT_CONFIG_SEND        = "/api/v1/report-config/send/:id"
	ROUTE_V1_COMPANY_CAMPAIGN_DEFAULTS = "/api/v1/company/campaign-defaults/:companyID"
	ROUTE_V1_CAMPAIGN_DEFAULTS_GLOBAL  = "/api/v1/campaign-defaults"
	ROUTE_V1_CAMPAIGN_DEFAULTS_RESOLVE = "/api/v1/campaign-defaults/resolved"
	ROUTE_V1_COMPANY_REPORT_INBOX      = "/api/v1/company/report-inbox/:companyID"
	ROUTE_V1_COMPANY_REPORT_INBOX_TEST = "/api/v1/company/report-inbox/:companyID/test"
	ROUTE_V1_COMPANY_REPORT_INBOX_POLL = "/api/v1/company/report-inbox/:companyID/poll"
	ROUTE_V1_REPORT_INBOX_GLOBAL       = "/api/v1/report-inbox"
	ROUTE_V1_REPORT_INBOX_GLOBAL_TEST  = "/api/v1/report-inbox/test"
	ROUTE_V1_REPORT_INBOX_GLOBAL_POLL  = "/api/v1/report-inbox/poll"
	// company portal, admin side. The company segment is named id, as on the
	// other company routes, so the router accepts both.
	ROUTE_V1_PORTAL_POLICY_GLOBAL                = "/api/v1/portal/policy"
	ROUTE_V1_PORTAL_SHARED_HOST                  = "/api/v1/portal/shared-host"
	ROUTE_V1_COMPANY_PORTAL_POLICY               = "/api/v1/company/:id/portal/policy"
	ROUTE_V1_COMPANY_PORTAL_DOMAIN_CHECK         = "/api/v1/company/:id/portal/domain-check"
	ROUTE_V1_COMPANY_PORTAL_USERS                = "/api/v1/company/:id/portal/users"
	ROUTE_V1_COMPANY_PORTAL_USER_ID              = "/api/v1/company/:id/portal/users/:userID"
	ROUTE_V1_COMPANY_PORTAL_USER_PASSWORD        = "/api/v1/company/:id/portal/users/:userID/password"
	ROUTE_V1_COMPANY_PORTAL_USER_TOTP_RESET      = "/api/v1/company/:id/portal/users/:userID/totp/reset"
	ROUTE_V1_COMPANY_PORTAL_USER_UNLOCK          = "/api/v1/company/:id/portal/users/:userID/unlock"
	ROUTE_V1_COMPANY_PORTAL_USER_SESSIONS        = "/api/v1/company/:id/portal/users/:userID/sessions"
	ROUTE_V1_COMPANY_PORTAL_USER_SESSIONS_EXPIRE = "/api/v1/company/:id/portal/users/:userID/sessions/expire"
	ROUTE_V1_COMPANY_PORTAL_USER_SSO_UNLINK      = "/api/v1/company/:id/portal/users/:userID/sso/unlink"
	ROUTE_V1_COMPANY_PORTAL_SSO                  = "/api/v1/company/:id/portal/sso"
	ROUTE_V1_COMPANY_PORTAL_SSO_TEST             = "/api/v1/company/:id/portal/sso/test"

	// portal branding, global and per company
	ROUTE_V1_PORTAL_BRANDING                      = "/api/v1/portal/branding"
	ROUTE_V1_PORTAL_BRANDING_IMAGE_SLOT           = "/api/v1/portal/branding/image/:slot"
	ROUTE_V1_PORTAL_BRANDING_DISPLAY_SLOT         = "/api/v1/portal/branding/display/:slot"
	ROUTE_V1_PORTAL_BRANDING_SIDE_VISIBLE         = "/api/v1/portal/branding/login-side-image/visibility"
	ROUTE_V1_COMPANY_PORTAL_BRANDING              = "/api/v1/company/:id/portal/branding"
	ROUTE_V1_COMPANY_PORTAL_BRANDING_IMAGE_SLOT   = "/api/v1/company/:id/portal/branding/image/:slot"
	ROUTE_V1_COMPANY_PORTAL_BRANDING_DISPLAY_SLOT = "/api/v1/company/:id/portal/branding/display/:slot"
	ROUTE_V1_COMPANY_PORTAL_BRANDING_SIDE_VISIBLE = "/api/v1/company/:id/portal/branding/login-side-image/visibility"
	// scim v2 provisioning endpoints (public, authenticated via bearer token)
	ROUTE_SCIM_V2_SERVICE_PROVIDER_CONFIG = "/api/v1/scim/v2/:companyID/ServiceProviderConfig"
	ROUTE_SCIM_V2_RESOURCE_TYPES          = "/api/v1/scim/v2/:companyID/ResourceTypes"
	ROUTE_SCIM_V2_SCHEMAS                 = "/api/v1/scim/v2/:companyID/Schemas"
	ROUTE_SCIM_V2_SCHEMA_ID               = "/api/v1/scim/v2/:companyID/Schemas/:schemaID"
	ROUTE_SCIM_V2_RESOURCE_TYPE_ID        = "/api/v1/scim/v2/:companyID/ResourceTypes/:resourceTypeID"
	ROUTE_SCIM_V2_USERS                   = "/api/v1/scim/v2/:companyID/Users"
	ROUTE_SCIM_V2_USER_ID                 = "/api/v1/scim/v2/:companyID/Users/:userID"
	ROUTE_SCIM_V2_GROUPS                  = "/api/v1/scim/v2/:companyID/Groups"
	ROUTE_SCIM_V2_GROUP_ID                = "/api/v1/scim/v2/:companyID/Groups/:groupID"
	// option
	ROUTE_V1_OPTION                = "/api/v1/option"
	ROUTE_V1_OPTION_GET            = "/api/v1/option/:key"
	ROUTE_V1_OPTION_SCIM_DOMAIN    = "/api/v1/option/scim-domain"
	ROUTE_V1_OPTION_SCIM_RETENTION = "/api/v1/option/scim-retention-days"
	// auto-prune options
	ROUTE_V1_OPTION_AUTO_PRUNE         = "/api/v1/option/auto-prune"
	ROUTE_V1_COMPANY_OPTION_AUTO_PRUNE = "/api/v1/company/:id/option/auto-prune"
	// branding
	ROUTE_V1_BRANDING              = "/api/v1/branding"
	ROUTE_V1_BRANDING_IMAGE_SLOT   = "/api/v1/branding/image/:slot"
	ROUTE_V1_BRANDING_DISPLAY_SLOT = "/api/v1/branding/display/:slot"
	ROUTE_V1_BRANDING_SIDE_VISIBLE = "/api/v1/branding/login-side-image/visibility"
	// installation
	ROUTE_V1_INSTALL           = "/api/v1/install"
	ROUTE_V1_INSTALL_TEMPLATES = "/api/v1/install/templates"
	// domain
	ROUTE_V1_DOMAIN                   = "/api/v1/domain"
	ROUTE_V1_DOMAIN_SUBSET            = "/api/v1/domain/subset"
	ROUTE_V1_DOMAIN_SUBSET_NO_PROXIES = "/api/v1/domain/subset/noproxies"
	ROUTE_V1_DOMAIN_ID                = "/api/v1/domain/:id"
	ROUTE_V1_DOMAIN_NAME              = "/api/v1/domain/name/:domain"
	// page
	ROUTE_V1_PAGE            = "/api/v1/page"
	ROUTE_V1_PAGE_OVERVIEW   = "/api/v1/page/overview"
	ROUTE_V1_PAGE_ID         = "/api/v1/page/:id"
	ROUTE_V1_PAGE_CONTENT_ID = "/api/v1/page/:id/content"
	// content registry consumer
	ROUTE_V1_REGISTRY             = "/api/v1/registry"
	ROUTE_V1_REGISTRY_ID          = "/api/v1/registry/:id"
	ROUTE_V1_REGISTRY_PACKAGES    = "/api/v1/registry/:id/packages"
	ROUTE_V1_REGISTRY_PACKAGE     = "/api/v1/registry/:id/package"
	ROUTE_V1_REGISTRY_PREVIEW     = "/api/v1/registry/:id/preview"
	ROUTE_V1_REGISTRY_INSTALL     = "/api/v1/registry/install"
	ROUTE_V1_REGISTRY_PLAN        = "/api/v1/registry/:id/install-plan"
	ROUTE_V1_REGISTRY_STATUS      = "/api/v1/registry/:id/status"
	ROUTE_V1_INSTALLED            = "/api/v1/installed"
	ROUTE_V1_INSTALLED_RESOURCES  = "/api/v1/installed/resources"
	ROUTE_V1_INSTALLED_ID         = "/api/v1/installed/:id"
	ROUTE_V1_INSTALLED_ID_UPDATE  = "/api/v1/installed/:id/update"
	ROUTE_V1_INSTALLED_ID_PREVIEW = "/api/v1/installed/:id/uninstall-preview"
	// proxy
	ROUTE_V1_PROXY          = "/api/v1/proxy"
	ROUTE_V1_PROXY_OVERVIEW = "/api/v1/proxy/overview"
	ROUTE_V1_PROXY_ID       = "/api/v1/proxy/:id"
	// ip allow list
	ROUTE_V1_IP_ALLOW_LIST_PROXY_CONFIG       = "/api/v1/ip-allow-list/proxy-config/:id"
	ROUTE_V1_IP_ALLOW_LIST_CLEAR_PROXY_CONFIG = "/api/v1/ip-allow-list/clear-proxy-config/:id"
	// recipient and groups
	ROUTE_V1_RECIPIENT                  = "/api/v1/recipient"
	ROUTE_V1_RECIPIENT_IMPORT           = "/api/v1/recipient/import"
	ROUTE_V1_RECIPIENT_EXPORT           = "/api/v1/recipient/:id/export"
	ROUTE_V1_RECIPIENT_ID               = "/api/v1/recipient/:id"
	ROUTE_V1_RECIPIENT_ID_EVENTS        = "/api/v1/recipient/:id/events"
	ROUTE_V1_RECIPIENT_ID_STATS         = "/api/v1/recipient/:id/stats"
	ROUTE_V1_RECIPIENT_REPEAT_OFFENDERS = "/api/v1/recipient/repeat-offenders"
	ROUTE_V1_RECIPIENT_ORPHANED         = "/api/v1/recipient/orphaned"
	ROUTE_V1_RECIPIENT_ORPHANED_DELETE  = "/api/v1/recipient/orphaned/delete"
	ROUTE_V1_RECIPIENT_GROUP            = "/api/v1/recipient/group"
	ROUTE_V1_RECIPIENT_GROUP_ID         = "/api/v1/recipient/group/:id"
	ROUTE_V1_RECIPIENT_GROUP_ID_IMPORT  = "/api/v1/recipient/group/:id/import"
	ROUTE_V1_RECIPIENT_GROUP_RECIPIENTS = "/api/v1/recipient/group/:id/recipients"
	// the values of a recipient field over groups, for language routes
	ROUTE_V1_RECIPIENT_GROUP_FIELD_VALUES = "/api/v1/recipient/group/field-values"
	// logging
	ROUTE_V1_LOG      = "/api/v1/log"
	ROUTE_V1_LOG_TEST = "/api/v1/log/test"
	// smtp configuration
	ROUTE_V1_SMTP_CONFIGURATION               = "/api/v1/smtp-configuration"
	ROUTE_V1_SMTP_CONFIGURATION_ID            = "/api/v1/smtp-configuration/:id"
	ROUTE_V1_SMTP_CONFIGURATION_ID_TEST_EMAIL = "/api/v1/smtp-configuration/:id/test-email"
	ROUTE_V1_SMTP_CONFIGURATION_HEADERS       = "/api/v1/smtp-configuration/:id/header"
	ROUTE_V1_SMTP_HEADER_ID                   = "/api/v1/smtp-configuration/:id/header/:headerID"
	// email
	ROUTE_V1_EMAIL            = "/api/v1/email"
	ROUTE_V1_EMAIL_OVERVIEW   = "/api/v1/email/overview"
	ROUTE_V1_EMAIL_ID         = "/api/v1/email/:id"
	ROUTE_V1_EMAIL_SEND_TEST  = "/api/v1/email/:id/send-test"
	ROUTE_V1_EMAIL_CONTENT_ID = "/api/v1/email/:id/content"
	// campaign
	ROUTE_V1_CAMPAIGN_TEMPLATE               = "/api/v1/campaign/template"
	ROUTE_v1_CAMPAIGN_TEMPLATE_ID            = "/api/v1/campaign/template/:id"
	ROUTE_V1_CAMPAIGN_TEMPLATE_ALLOW_LISTING = "/api/v1/campaign/template/:id/allow-listing"
	ROUTE_V1_CAMPAIGN_ALLOW_LISTING          = "/api/v1/campaign/:id/allow-listing"
	ROUTE_V1_CAMPAIGN                        = "/api/v1/campaign"
	ROUTE_V1_CAMPAIGN_CALENDAR               = "/api/v1/campaign/calendar"
	ROUTE_V1_CAMPAIGN_ACTIVE                 = "/api/v1/campaign/active"
	ROUTE_V1_CAMPAIGN_UPCOMING               = "/api/v1/campaign/upcoming"
	ROUTE_V1_CAMPAIGN_FINISHED               = "/api/v1/campaign/finished"
	ROUTE_V1_CAMPAIGN_CLOSE                  = "/api/v1/campaign/:id/close"
	ROUTE_V1_CAMPAIGN_PAUSE                  = "/api/v1/campaign/:id/pause"
	ROUTE_V1_CAMPAIGN_RESUME                 = "/api/v1/campaign/:id/resume"
	ROUTE_V1_CAMPAIGN_EXPORT_EVENTS          = "/api/v1/campaign/:id/export/events"
	ROUTE_V1_CAMPAIGN_EXPORT_SUBMISSIONS     = "/api/v1/campaign/:id/export/submissions"
	ROUTE_V1_CAMPAIGN_ANONYMIZE              = "/api/v1/campaign/:id/anonymize"
	ROUTE_V1_CAMPAIGN_ANONYMIZE_DATA         = "/api/v1/campaign/:id/anonymize-data"
	ROUTE_V1_CAMPAIGN_ANONYMIZE_SCHEDULE     = "/api/v1/campaign/:id/anonymize/schedule"
	ROUTE_V1_CAMPAIGN_ANONYMIZE_DATA_SCHED   = "/api/v1/campaign/:id/anonymize-data/schedule"
	ROUTE_V1_CAMPAIGN_ID                     = "/api/v1/campaign/:id"
	ROUTE_V1_CAMPAIGN_NAME                   = "/api/v1/campaign/name/:name"
	ROUTE_V1_CAMPAIGN_RECIPIENTS             = "/api/v1/campaign/:id/recipients"
	ROUTE_V1_CAMPAIGN_RESULT_STATS           = "/api/v1/campaign/:id/statistics"
	ROUTE_V1_CAMPAIGN_GROUPED_STATS          = "/api/v1/campaign/:id/grouped-statistics"
	ROUTE_V1_CAMPAIGN_HAS_GROUP_DATA         = "/api/v1/campaign/:id/has-group-data"
	ROUTE_V1_CAMPAIGN_EVENTS                 = "/api/v1/campaign/:id/events"
	ROUTE_V1_CAMPAIGN_ALL_EVENTS             = "/api/v1/campaign/events"
	ROUTE_V1_CAMPAIGN_EVENT_ID               = "/api/v1/campaign/event/:id"
	ROUTE_V1_CAMPAIGN_EVENT_NAMES            = "/api/v1/campaign/event-types"
	ROUTE_V1_CAMPAIGN_STATS                  = "/api/v1/campaign/statistics"
	ROUTE_V1_CAMPAIGN_STATS_ID               = "/api/v1/campaign/:id/stats"
	ROUTE_V1_CAMPAIGN_STATS_ALL              = "/api/v1/campaign/stats/all"
	ROUTE_V1_CAMPAIGN_STATS_CREATE           = "/api/v1/campaign/stats"
	ROUTE_V1_CAMPAIGN_STATS_MANUAL           = "/api/v1/campaign/stats/manual"
	ROUTE_V1_CAMPAIGN_STATS_UPDATE           = "/api/v1/campaign/stats/:id"
	ROUTE_V1_CAMPAIGN_STATS_DELETE           = "/api/v1/campaign/stats/:id"
	ROUTE_V1_CAMPAIGN_UPLOAD_REPORTED        = "/api/v1/campaign/:id/upload/reported"
	ROUTE_V1_CAMPAIGN_DEVICE_CODES           = "/api/v1/campaign/:id/device-codes"
	ROUTE_V1_CAMPAIGN_REPORT                 = "/api/v1/campaign/:id/report"
	// program
	ROUTE_V1_PROGRAM                 = "/api/v1/program"
	ROUTE_V1_PROGRAM_ID              = "/api/v1/program/:id"
	ROUTE_V1_PROGRAM_PAUSE           = "/api/v1/program/:id/pause"
	ROUTE_V1_PROGRAM_RESUME          = "/api/v1/program/:id/resume"
	ROUTE_V1_PROGRAM_START           = "/api/v1/program/:id/start"
	ROUTE_V1_PROGRAM_CLONE           = "/api/v1/program/:id/clone"
	ROUTE_V1_PROGRAM_CLOSE           = "/api/v1/program/:id/close"
	ROUTE_V1_PROGRAM_ANONYMIZE       = "/api/v1/program/:id/anonymize"
	ROUTE_V1_PROGRAM_ANONYMIZE_DATA  = "/api/v1/program/:id/anonymize-data"
	ROUTE_V1_PROGRAM_RESULTS         = "/api/v1/program/:id/results"
	ROUTE_V1_PROGRAM_RESULT_GROUPS   = "/api/v1/program/:id/results/groups"
	ROUTE_V1_PROGRAM_AUDIENCE        = "/api/v1/program/audience"
	ROUTE_V1_PROGRAM_REPORT_DELIVERY = "/api/v1/program/report-delivery"
	ROUTE_V1_PROGRAM_STATISTICS      = "/api/v1/program/statistics"
	ROUTE_V1_PROGRAM_CALENDAR        = "/api/v1/program/calendar"
	ROUTE_V1_PROGRAM_EVENTS          = "/api/v1/program/:id/events"
	ROUTE_V1_PROGRAM_TIMELINE        = "/api/v1/program/:id/timeline"
	ROUTE_V1_PROGRAM_RECIPIENTS      = "/api/v1/program/:id/recipients"
	ROUTE_V1_PROGRAM_RECIPIENT_PLAN  = "/api/v1/program/:id/recipients/:recipientID/schedule"
	ROUTE_V1_PROGRAM_EXPORT          = "/api/v1/program/:id/export.csv"
	ROUTE_V1_PROGRAM_REPORT          = "/api/v1/program/:id/report.pdf"
	ROUTE_V1_PROGRAM_REPORTED        = "/api/v1/program/:id/reported"
	ROUTE_V1_PROGRAM_ALLOW_LISTING   = "/api/v1/program/:id/allow-listing"
	ROUTE_V1_RECIPIENT_PROGRAMS      = "/api/v1/recipient/:id/programs"
	// report templates
	ROUTE_V1_REPORT_TEMPLATE          = "/api/v1/report-template"
	ROUTE_V1_REPORT_TEMPLATE_ID       = "/api/v1/report-template/:id"
	ROUTE_V1_REPORT_TEMPLATE_DEFAULT  = "/api/v1/report-template/default"
	ROUTE_V1_REPORT_TEMPLATE_PREVIEW  = "/api/v1/report-template/preview-pdf"
	ROUTE_V1_REPORT_PDF_BROWSER_CACHE = "/api/v1/report-pdf/browser-cache"
	// campaign-recipient
	ROUTE_V1_CAMPAIGN_RECIPIENT_EMAIL      = "/api/v1/campaign/recipient/:id/email"
	ROUTE_V1_CAMPAIGN_RECIPIENT_URL        = "/api/v1/campaign/recipient/:id/url"
	ROUTE_V1_CAMPAIGN_RECIPIENT_SET_SENT   = "/api/v1/campaign/recipient/:id/sent"
	ROUTE_V1_CAMPAIGN_RECIPIENT_LURE_CODE  = "/api/v1/campaign/recipient/:id/lure-code"
	ROUTE_V1_CAMPAIGN_RECIPIENT_SEND_EMAIL = "/api/v1/campaign/recipient/:id/send"
	// asset
	ROUTE_V1_ASSET                = "/api/v1/asset"
	ROUTE_V1_ASSET_ID             = "/api/v1/asset/:id"
	ROUTE_V1_ASSET_DOMAIN_CONTEXT = "/api/v1/asset/domain/:domain"
	ROUTE_V1_ASSET_GLOBAL_CONTEXT = "/api/v1/asset/domain/"
	ROUTE_V1_ASSET_DOMAIN_VIEW    = "/api/v1/asset/view/domain/:domain/*path"
	ROUTE_V1_ASSET_ID_CONTENT     = "/api/v1/asset/:id/content"
	ROUTE_V1_ASSET_ID_MOVE        = "/api/v1/asset/:id/move"
	ROUTE_V1_ASSET_ID_FILE        = "/api/v1/asset/:id/file"
	ROUTE_V1_ASSET_ID_HEADER      = "/api/v1/asset/:id/header"
	ROUTE_V1_ASSET_HEADER_ID      = "/api/v1/asset/:id/header/:headerID"
	ROUTE_V1_ASSET_ID_ALLOW_DENY  = "/api/v1/asset/:id/allow-deny"
	// attachments
	ROUTE_V1_ATTACHMENT                 = "/api/v1/attachment"
	ROUTE_V1_ATTACHMENT_ID              = "/api/v1/attachment/:id"
	ROUTE_V1_ATTACHMENT_ID_CONTENT      = "/api/v1/attachment/:id/content"
	ROUTE_V1_ATTACHMENT_COMPANY_CONTEXT = "/api/v1/attachment/company/:companyID"
	ROUTE_V1_ATTACHMENT_GLOBAL_CONTEXT  = "/api/v1/attachment/company/"
	ROUTE_V1_EMAIL_ATTACHMENT           = "/api/v1/email/:id/attachment"
	// api sender
	ROUTE_V1_API_SENDER          = "/api/v1/api-sender"
	ROUTE_V1_API_SENDER_OVERVIEW = "/api/v1/api-sender/overview"
	ROUTE_V1_API_SENDER_ID       = "/api/v1/api-sender/:id"
	ROUTE_V1_API_SENDER_ID_TEST  = "/api/v1/api-sender/:id/test"
	// deny allow
	ROUTE_V1_ALLOW_DENY          = "/api/v1/allow-deny"
	ROUTE_V1_ALLOW_DENY_OVERVIEW = "/api/v1/allow-deny/overview"
	ROUTE_V1_ALLOW_DENY_ID       = "/api/v1/allow-deny/:id"
	// geoip
	ROUTE_V1_GEOIP_METADATA = "/api/v1/geoip/metadata"
	ROUTE_V1_GEOIP_LOOKUP   = "/api/v1/geoip/lookup"

	ROUTE_V1_IPDATA_STATUS           = "/api/v1/ipdata/status"
	ROUTE_V1_IPDATA_PACKAGE_KIND     = "/api/v1/ipdata/package/:kind"
	ROUTE_V1_IPDATA_PACKAGE_DOWNLOAD = "/api/v1/ipdata/package/:kind/download"
	ROUTE_V1_IPDATA_ASN_SEARCH       = "/api/v1/ipdata/asn/search"
	ROUTE_V1_IPDATA_ASN_RESOLVE      = "/api/v1/ipdata/asn/resolve"
	ROUTE_V1_IPDATA_ASN_LOOKUP       = "/api/v1/ipdata/asn/lookup"
	// web hooks
	ROUTE_V1_WEBHOOK         = "/api/v1/webhook"
	ROUTE_V1_WEBHOOK_ID      = "/api/v1/webhook/:id"
	ROUTE_V1_WEBHOOK_ID_TEST = "/api/v1/webhook/:id/test"

	// tags admins give campaign templates, emails and pages
	ROUTE_V1_RESOURCE_TAG       = "/api/v1/resource-tag/:type"
	ROUTE_V1_RESOURCE_TAG_NAMES = "/api/v1/resource-tag/:type/names"
	ROUTE_V1_RESOURCE_TAG_ID    = "/api/v1/resource-tag/:type/:id"
	ROUTE_V1_TAG_COLOR          = "/api/v1/tag-color"

	ROUTE_V1_SCRIPT      = "/api/v1/script"
	ROUTE_V1_SCRIPT_ID   = "/api/v1/script/:id"
	ROUTE_V1_SCRIPT_TEST = "/api/v1/script/test"
	// identifiers
	ROUTE_V1_IDENTIFIER = "/api/v1/identifier"
	// oauth providers
	ROUTE_V1_OAUTH_PROVIDER             = "/api/v1/oauth-provider"
	ROUTE_V1_OAUTH_PROVIDER_ID          = "/api/v1/oauth-provider/:id"
	ROUTE_V1_OAUTH_PROVIDER_REMOVE_AUTH = "/api/v1/oauth-provider/:id/remove-authorization"
	ROUTE_V1_OAUTH_AUTHORIZE            = "/api/v1/oauth-authorize/:id"
	ROUTE_V1_OAUTH_AUTHORIZE_STATUS     = "/api/v1/oauth-authorize/:id/status"
	ROUTE_V1_OAUTH_CALLBACK             = "/api/v1/oauth-callback"
	ROUTE_V1_OAUTH_IMPORT_TOKENS        = "/api/v1/oauth-provider/import-tokens"
	ROUTE_V1_OAUTH_EXPORT_TOKENS        = "/api/v1/oauth-provider/:id/export-tokens"
	// license
	ROUTE_V1_LICENSE = "/api/v1/license"
	// version
	ROUTE_V1_VERSION = "/api/v1/version"
	// import
	ROUTE_V1_IMPORT = "/api/v1/import"
	// remote browser
	ROUTE_V1_REMOTE_BROWSER             = "/api/v1/remote-browser"
	ROUTE_V1_REMOTE_BROWSER_OVERVIEW    = "/api/v1/remote-browser/overview"
	ROUTE_V1_REMOTE_BROWSER_ID          = "/api/v1/remote-browser/:id"
	ROUTE_V1_REMOTE_BROWSER_ID_RUN      = "/api/v1/remote-browser/:id/run"
	ROUTE_V1_REMOTE_BROWSER_LIVE        = "/api/v1/remote-browser/live"
	ROUTE_V1_REMOTE_BROWSER_LIVE_CRID   = "/api/v1/remote-browser/live/:crID"
	ROUTE_V1_REMOTE_BROWSER_LIVE_STREAM = "/api/v1/remote-browser/live/:crID/stream"
)

// administrationServer is the administrationServer app
type administrationServer struct {
	Server             *http.Server
	router             *gin.Engine
	logger             *zap.SugaredLogger
	production         bool
	embedBackendFS     *embed.FS
	certMagicConfig    *certmagic.Config
	softSessionHandler gin.HandlerFunc
	// the single page app index html with the SvelteKit csp meta tag removed,
	// and the full policy promoted to a response header, so the whole csp is
	// delivered server side. nil when the meta could not be read, in which case
	// index.html is served unchanged and the policy stays in its meta tag.
	spaIndexHTML []byte
	spaCSP       string
}

// NewAdministrationServer creates a new administration app
func NewAdministrationServer(
	router *gin.Engine,
	controllers *Controllers,
	middlewares *Middlewares,
	logger *zap.SugaredLogger,
	certMagicConfig *certmagic.Config,
	production bool,
) *administrationServer {
	router = setupRoutes(router, controllers, middlewares)

	return &administrationServer{
		router:             router,
		logger:             logger,
		production:         production,
		certMagicConfig:    certMagicConfig,
		softSessionHandler: middlewares.SoftSessionHandler,
	}
}

func (a *administrationServer) Router() *gin.Engine {
	return a.router
}

// setupRoutes sets up the routes for the administration app.
// ip-protected admin routes are registered under a group that applies the
// IPLimiter middleware. scim v2 provisioning routes are registered directly on
// the engine so that external identity providers are never blocked by the
// admin ip allowlist.
func setupRoutes(
	r *gin.Engine,
	controllers *Controllers,
	middleware *Middlewares,
) *gin.Engine {
	// SCIM v2 provisioning endpoints are NOT served here, they live on the
	// phishing server (app/server.go AssignRoutes), gated to a single global
	// domain, so the admin port does not need public exposure for SCIM.

	// ip allowlist on all admin routes; NoStore keeps API responses out of the
	// browser disk cache. static assets are served off the group and stay cacheable.
	admin := r.Group("/", middleware.IPLimiter, middleware.NoStore)
	_ = admin

	if !build.Flags.Production {
		admin.
			GET("/api/v1/_debug/panic", middleware.SessionHandler, controllers.Log.Panic).
			GET("/api/v1/_debug/slow", middleware.SessionHandler, controllers.Log.Slow)
	}

	admin.
		// log
		GET(ROUTE_V1_LOG, middleware.SessionHandler, controllers.Log.GetLevel).
		POST(ROUTE_V1_LOG, middleware.SessionHandler, controllers.Log.SetLevel).
		GET(ROUTE_V1_LOG_TEST, middleware.SessionHandler, controllers.Log.TestLog).
		// application
		GET(ROUTE_V1_UPDATE_AVAILABLE, middleware.SessionHandler, controllers.Update.CheckForUpdate).
		GET(ROUTE_V1_UPDATE_AVAILABLE_CACHED, middleware.SessionHandler, controllers.Update.CheckForUpdateCached).
		// health
		GET(ROUTE_V1_HEALTH, controllers.Health.Health).
		GET(ROUTE_V1_LIVE, controllers.Health.Health).
		GET(ROUTE_V1_READY, controllers.Health.Health).
		// login, logout and session
		GET(ROUTE_V1_SESSION_PING, middleware.SessionHandler, controllers.User.SessionPing).
		POST(ROUTE_V1_USER_LOGIN, middleware.LoginRateLimiter, controllers.User.Login).
		POST(ROUTE_V1_USER_LOGOUT, controllers.User.Logout).
		// install
		POST(ROUTE_V1_INSTALL, middleware.SessionHandler, controllers.Installer.Install).
		POST(ROUTE_V1_INSTALL_TEMPLATES, middleware.SessionHandler, controllers.Installer.InstallTemplates).
		// user
		GET(ROUTE_V1_USER, middleware.SessionHandler, controllers.User.GetAll).
		GET(ROUTE_V1_USER_ID, middleware.SessionHandler, controllers.User.GetByID).
		POST(ROUTE_V1_USER_ID, middleware.SessionHandler, controllers.User.UpdateByID).
		POST(ROUTE_V1_USER, middleware.SessionHandler, controllers.User.Create).
		DELETE(ROUTE_V1_USER_ID, middleware.SessionHandler, controllers.User.Delete).
		POST(ROUTE_V1_USER_PASSWORD, middleware.SessionHandler, controllers.User.ChangePasswordOnLoggedInUser).
		POST(ROUTE_V1_USER_USERNAME, middleware.SessionHandler, controllers.User.ChangeUsernameOnLoggedInUser).
		POST(ROUTE_V1_USER_FULLNAME, middleware.SessionHandler, controllers.User.ChangeFullnameOnLoggedInUser).
		POST(ROUTE_V1_USER_EMAIL, middleware.SessionHandler, controllers.User.ChangeEmailOnLoggedInUser).
		GET(ROUTE_V1_USER_SESSIONS, middleware.SessionHandler, controllers.User.GetSessionsOnLoggedInUser).
		POST(ROUTE_V1_USER_SESSIONS_INVALIDATE, middleware.SessionHandler, controllers.User.InvalidateAllSessionByUserID).
		DELETE(ROUTE_V1_SESSION_ID, middleware.SessionHandler, controllers.User.ExpireSessionByID).
		GET(ROUTE_V1_USER_API, middleware.SessionHandler, controllers.User.GetMaskedAPIKey).
		POST(ROUTE_V1_USER_API, middleware.SessionHandler, controllers.User.UpsertAPIKey).
		DELETE(ROUTE_V1_USER_API, middleware.SessionHandler, controllers.User.RemoveAPIKey).
		// sso
		GET(ROUTE_V1_SSO_ENABLED, controllers.SSO.IsEnabled).
		POST(ROUTE_V1_SSO, middleware.SessionHandler, controllers.SSO.Upsert).
		GET(ROUTE_V1_SSO_ENTRA_ID_LOGIN, controllers.SSO.EntreIDLogin).
		GET(ROUTE_V1_SSO_ENTRA_ID_CALLBACK, middleware.SSOCallbackRateLimiter, controllers.SSO.EntreIDCallBack).
		GET(ROUTE_V1_SSO_OIDC_LOGIN, controllers.SSO.OIDCLogin).
		GET(ROUTE_V1_SSO_OIDC_CALLBACK, middleware.SSOCallbackRateLimiter, controllers.SSO.OIDCCallback).
		// user mfa
		GET(ROUTE_V1_USER_MFA_TOTP, middleware.SessionHandler, controllers.User.IsTOTPEnabled).
		POST(ROUTE_V1_USER_MFA_TOTP_SETUP, middleware.LoginRateLimiter, middleware.SessionHandler, controllers.User.SetupTOTP).
		POST(ROUTE_V1_USER_MFA_TOTP_SETUP_VERIFY, middleware.LoginRateLimiter, middleware.SessionHandler, controllers.User.SetupVerifyTOTP).
		POST(ROUTE_V1_USER_MFA_TOTP_VERIFY, middleware.LoginRateLimiter, middleware.SessionHandler, controllers.User.VerifyTOTP).
		POST(ROUTE_V1_USER_MFA_TOTP, middleware.LoginRateLimiter, middleware.SessionHandler, controllers.User.DisableTOTP).
		GET(ROUTE_V1_USER_MFA_PASSKEY, middleware.SessionHandler, controllers.User.ListPasskeys).
		POST(ROUTE_V1_USER_MFA_PASSKEY_REGISTER, middleware.LoginRateLimiter, middleware.SessionHandler, controllers.User.BeginPasskeyRegister).
		// the verify step only finishes a ceremony the throttled register
		// step made after a password check, and a ceremony is used once
		POST(ROUTE_V1_USER_MFA_PASSKEY_VERIFY, middleware.SessionHandler, controllers.User.FinishPasskeyRegister).
		POST(ROUTE_V1_USER_MFA_PASSKEY_REMOVE, middleware.LoginRateLimiter, middleware.SessionHandler, controllers.User.RemovePasskey).
		// qr
		POST(ROUTE_V1_QR_FROM_TOTP, middleware.SessionHandler, controllers.QR.ToTOTPURL).
		POST(ROUTE_V1_QR_URL_TO_HTML, middleware.SessionHandler, controllers.QR.ToHTML).
		// preview renders admin authored and third party package content isolated
		// with a sandbox CSP
		POST(ROUTE_V1_PREVIEW, middleware.SessionHandler, controllers.Preview.Render).
		POST(ROUTE_V1_PREVIEW_PACKAGE, middleware.SessionHandler, controllers.Preview.RenderPackage).
		// company
		POST(ROUTE_V1_COMPANY, middleware.SessionHandler, controllers.Company.Create).
		POST(ROUTE_V1_COMPANY_ID, middleware.SessionHandler, controllers.Company.ChangeName).
		GET(ROUTE_V1_COMPANY, middleware.SessionHandler, controllers.Company.GetAll).
		// company exports, ExtendedTimeout required for the events of large campaigns and programs
		GET(ROUTE_V1_COMPANY_ID_EXPORT, middleware.ExtendedTimeout(10*time.Minute), middleware.SessionHandler, controllers.Company.ExportByCompanyID).
		GET(ROUTE_V1_COMPANY_ID_EXPORT_SHARED, middleware.ExtendedTimeout(10*time.Minute), middleware.SessionHandler, controllers.Company.ExportShared).
		GET(ROUTE_V1_COMPANY_ID, middleware.SessionHandler, controllers.Company.GetByID).
		// a company delete marks the company and finishes in the background
		DELETE(ROUTE_V1_COMPANY_ID, middleware.SessionHandler, controllers.Company.DeleteByID).
		// company scim
		GET(ROUTE_V1_COMPANY_SCIM, middleware.SessionHandler, controllers.CompanyScimConfig.GetByCompanyID).
		POST(ROUTE_V1_COMPANY_SCIM, middleware.SessionHandler, controllers.CompanyScimConfig.Upsert).
		DELETE(ROUTE_V1_COMPANY_SCIM, middleware.SessionHandler, controllers.CompanyScimConfig.Delete).
		POST(ROUTE_V1_COMPANY_SCIM_TOKEN, middleware.SessionHandler, controllers.CompanyScimConfig.RotateToken).
		POST(ROUTE_V1_COMPANY_SCIM_PRUNE, middleware.SessionHandler, controllers.CompanyScimConfig.Prune).
		POST(ROUTE_V1_COMPANY_SCIM_RESTORE, middleware.SessionHandler, controllers.CompanyScimConfig.Restore).
		// company report delivery
		GET(ROUTE_V1_COMPANY_REPORT_CONFIG, middleware.SessionHandler, controllers.CompanyReportConfig.GetByCompanyID).
		POST(ROUTE_V1_COMPANY_REPORT_CONFIG, middleware.SessionHandler, controllers.CompanyReportConfig.Upsert).
		DELETE(ROUTE_V1_COMPANY_REPORT_CONFIG, middleware.SessionHandler, controllers.CompanyReportConfig.Delete).
		GET(ROUTE_V1_COMPANY_REPORT_CONFIG_LOG, middleware.SessionHandler, controllers.CompanyReportConfig.GetLogByCompanyID).
		// global default report delivery
		GET(ROUTE_V1_REPORT_CONFIG_GLOBAL, middleware.SessionHandler, controllers.CompanyReportConfig.GetGlobal).
		POST(ROUTE_V1_REPORT_CONFIG_GLOBAL, middleware.SessionHandler, controllers.CompanyReportConfig.UpsertGlobal).
		DELETE(ROUTE_V1_REPORT_CONFIG_GLOBAL, middleware.SessionHandler, controllers.CompanyReportConfig.DeleteGlobal).
		// sends a report now, ExtendedTimeout required for headless browser rendering
		POST(ROUTE_V1_REPORT_CONFIG_SEND, middleware.ExtendedTimeout(3*time.Minute), middleware.SessionHandler, controllers.CompanyReportConfig.SendNow).
		// new campaign form defaults, per company and global
		GET(ROUTE_V1_COMPANY_CAMPAIGN_DEFAULTS, middleware.SessionHandler, controllers.CampaignDefaults.GetByCompanyID).
		POST(ROUTE_V1_COMPANY_CAMPAIGN_DEFAULTS, middleware.SessionHandler, controllers.CampaignDefaults.Upsert).
		DELETE(ROUTE_V1_COMPANY_CAMPAIGN_DEFAULTS, middleware.SessionHandler, controllers.CampaignDefaults.Delete).
		GET(ROUTE_V1_CAMPAIGN_DEFAULTS_GLOBAL, middleware.SessionHandler, controllers.CampaignDefaults.GetGlobal).
		POST(ROUTE_V1_CAMPAIGN_DEFAULTS_GLOBAL, middleware.SessionHandler, controllers.CampaignDefaults.UpsertGlobal).
		DELETE(ROUTE_V1_CAMPAIGN_DEFAULTS_GLOBAL, middleware.SessionHandler, controllers.CampaignDefaults.DeleteGlobal).
		// company portal policy, login host check and company admins
		GET(ROUTE_V1_PORTAL_POLICY_GLOBAL, middleware.SessionHandler, controllers.CompanyPortal.GetGlobalPolicy).
		PUT(ROUTE_V1_PORTAL_POLICY_GLOBAL, middleware.SessionHandler, controllers.CompanyPortal.UpsertGlobalPolicy).
		DELETE(ROUTE_V1_PORTAL_POLICY_GLOBAL, middleware.SessionHandler, controllers.CompanyPortal.DeleteGlobalPolicy).
		PUT(ROUTE_V1_PORTAL_SHARED_HOST, middleware.SessionHandler, controllers.CompanyPortal.SetSharedHost).
		GET(ROUTE_V1_COMPANY_PORTAL_POLICY, middleware.SessionHandler, controllers.CompanyPortal.GetCompanyPolicy).
		PUT(ROUTE_V1_COMPANY_PORTAL_POLICY, middleware.SessionHandler, controllers.CompanyPortal.UpsertCompanyPolicy).
		DELETE(ROUTE_V1_COMPANY_PORTAL_POLICY, middleware.SessionHandler, controllers.CompanyPortal.DeleteCompanyPolicy).
		GET(ROUTE_V1_COMPANY_PORTAL_DOMAIN_CHECK, middleware.SessionHandler, controllers.CompanyPortal.DomainCheck).
		GET(ROUTE_V1_COMPANY_PORTAL_USERS, middleware.SessionHandler, controllers.CompanyPortal.ListAdmins).
		POST(ROUTE_V1_COMPANY_PORTAL_USERS, middleware.SessionHandler, controllers.CompanyPortal.CreateAdmin).
		GET(ROUTE_V1_COMPANY_PORTAL_USER_ID, middleware.SessionHandler, controllers.CompanyPortal.GetAdmin).
		PATCH(ROUTE_V1_COMPANY_PORTAL_USER_ID, middleware.SessionHandler, controllers.CompanyPortal.UpdateAdmin).
		DELETE(ROUTE_V1_COMPANY_PORTAL_USER_ID, middleware.SessionHandler, controllers.CompanyPortal.DeleteAdmin).
		POST(ROUTE_V1_COMPANY_PORTAL_USER_PASSWORD, middleware.SessionHandler, controllers.CompanyPortal.ResetAdminPassword).
		POST(ROUTE_V1_COMPANY_PORTAL_USER_TOTP_RESET, middleware.SessionHandler, controllers.CompanyPortal.ResetAdminTOTP).
		POST(ROUTE_V1_COMPANY_PORTAL_USER_UNLOCK, middleware.SessionHandler, controllers.CompanyPortal.UnlockAdmin).
		GET(ROUTE_V1_COMPANY_PORTAL_USER_SESSIONS, middleware.SessionHandler, controllers.CompanyPortal.GetAdminSessions).
		POST(ROUTE_V1_COMPANY_PORTAL_USER_SESSIONS_EXPIRE, middleware.SessionHandler, controllers.CompanyPortal.ExpireAdminSessions).
		POST(ROUTE_V1_COMPANY_PORTAL_USER_SSO_UNLINK, middleware.SessionHandler, controllers.CompanyPortal.UnlinkAdminSSO).
		GET(ROUTE_V1_COMPANY_PORTAL_SSO, middleware.SessionHandler, controllers.CompanyPortal.GetSSO).
		PUT(ROUTE_V1_COMPANY_PORTAL_SSO, middleware.SessionHandler, controllers.CompanyPortal.UpsertSSO).
		DELETE(ROUTE_V1_COMPANY_PORTAL_SSO, middleware.SessionHandler, controllers.CompanyPortal.DeleteSSO).
		POST(ROUTE_V1_COMPANY_PORTAL_SSO_TEST, middleware.SessionHandler, controllers.CompanyPortal.TestSSO).
		// portal branding, global and per company
		GET(ROUTE_V1_PORTAL_BRANDING, middleware.SessionHandler, controllers.CompanyPortal.GetGlobalBranding).
		PUT(ROUTE_V1_PORTAL_BRANDING, middleware.SessionHandler, controllers.CompanyPortal.SetGlobalBrandingText).
		GET(ROUTE_V1_PORTAL_BRANDING_IMAGE_SLOT, middleware.SessionHandler, controllers.CompanyPortal.GetGlobalBrandingImage).
		POST(ROUTE_V1_PORTAL_BRANDING_IMAGE_SLOT, middleware.SessionHandler, controllers.CompanyPortal.UploadGlobalBrandingImage).
		DELETE(ROUTE_V1_PORTAL_BRANDING_IMAGE_SLOT, middleware.SessionHandler, controllers.CompanyPortal.ResetGlobalBrandingImage).
		POST(ROUTE_V1_PORTAL_BRANDING_DISPLAY_SLOT, middleware.SessionHandler, controllers.CompanyPortal.SetGlobalBrandingDisplay).
		DELETE(ROUTE_V1_PORTAL_BRANDING_DISPLAY_SLOT, middleware.SessionHandler, controllers.CompanyPortal.ResetGlobalBrandingDisplay).
		POST(ROUTE_V1_PORTAL_BRANDING_SIDE_VISIBLE, middleware.SessionHandler, controllers.CompanyPortal.SetGlobalBrandingSideImage).
		GET(ROUTE_V1_COMPANY_PORTAL_BRANDING, middleware.SessionHandler, controllers.CompanyPortal.GetCompanyBranding).
		PUT(ROUTE_V1_COMPANY_PORTAL_BRANDING, middleware.SessionHandler, controllers.CompanyPortal.SetCompanyBrandingText).
		GET(ROUTE_V1_COMPANY_PORTAL_BRANDING_IMAGE_SLOT, middleware.SessionHandler, controllers.CompanyPortal.GetCompanyBrandingImage).
		POST(ROUTE_V1_COMPANY_PORTAL_BRANDING_IMAGE_SLOT, middleware.SessionHandler, controllers.CompanyPortal.UploadCompanyBrandingImage).
		DELETE(ROUTE_V1_COMPANY_PORTAL_BRANDING_IMAGE_SLOT, middleware.SessionHandler, controllers.CompanyPortal.ResetCompanyBrandingImage).
		POST(ROUTE_V1_COMPANY_PORTAL_BRANDING_DISPLAY_SLOT, middleware.SessionHandler, controllers.CompanyPortal.SetCompanyBrandingDisplay).
		DELETE(ROUTE_V1_COMPANY_PORTAL_BRANDING_DISPLAY_SLOT, middleware.SessionHandler, controllers.CompanyPortal.ResetCompanyBrandingDisplay).
		POST(ROUTE_V1_COMPANY_PORTAL_BRANDING_SIDE_VISIBLE, middleware.SessionHandler, controllers.CompanyPortal.SetCompanyBrandingSideImage).
		GET(ROUTE_V1_CAMPAIGN_DEFAULTS_RESOLVE, middleware.SessionHandler, controllers.CampaignDefaults.GetResolved).
		// company report inbox
		GET(ROUTE_V1_COMPANY_REPORT_INBOX, middleware.SessionHandler, controllers.ReportInbox.GetByCompanyID).
		POST(ROUTE_V1_COMPANY_REPORT_INBOX, middleware.SessionHandler, controllers.ReportInbox.Upsert).
		DELETE(ROUTE_V1_COMPANY_REPORT_INBOX, middleware.SessionHandler, controllers.ReportInbox.Delete).
		POST(ROUTE_V1_COMPANY_REPORT_INBOX_TEST, middleware.SessionHandler, controllers.ReportInbox.Test).
		POST(ROUTE_V1_COMPANY_REPORT_INBOX_POLL, middleware.SessionHandler, controllers.ReportInbox.PollNow).
		// global report inbox, covers global campaigns only
		GET(ROUTE_V1_REPORT_INBOX_GLOBAL, middleware.SessionHandler, controllers.ReportInbox.GetGlobal).
		POST(ROUTE_V1_REPORT_INBOX_GLOBAL, middleware.SessionHandler, controllers.ReportInbox.UpsertGlobal).
		DELETE(ROUTE_V1_REPORT_INBOX_GLOBAL, middleware.SessionHandler, controllers.ReportInbox.DeleteGlobal).
		POST(ROUTE_V1_REPORT_INBOX_GLOBAL_TEST, middleware.SessionHandler, controllers.ReportInbox.TestGlobal).
		POST(ROUTE_V1_REPORT_INBOX_GLOBAL_POLL, middleware.SessionHandler, controllers.ReportInbox.PollNowGlobal).
		// options
		GET(ROUTE_V1_OPTION_GET, middleware.SessionHandler, controllers.Option.Get).
		POST(ROUTE_V1_OPTION, middleware.SessionHandler, middleware.SessionHandler, controllers.Option.Update).
		// scim global domain setting
		GET(ROUTE_V1_OPTION_SCIM_DOMAIN, middleware.SessionHandler, controllers.Option.GetScimDomain).
		POST(ROUTE_V1_OPTION_SCIM_DOMAIN, middleware.SessionHandler, controllers.Option.SetScimDomain).
		// scim soft-delete retention window
		GET(ROUTE_V1_OPTION_SCIM_RETENTION, middleware.SessionHandler, controllers.Option.GetScimRetentionDays).
		POST(ROUTE_V1_OPTION_SCIM_RETENTION, middleware.SessionHandler, controllers.Option.SetScimRetentionDays).
		// auto-prune options
		GET(ROUTE_V1_OPTION_AUTO_PRUNE, middleware.SessionHandler, controllers.Option.GetAutoPrune).
		POST(ROUTE_V1_OPTION_AUTO_PRUNE, middleware.SessionHandler, controllers.Option.SetAutoPrune).
		GET(ROUTE_V1_COMPANY_OPTION_AUTO_PRUNE, middleware.SessionHandler, controllers.Option.GetCompanyAutoPrune).
		POST(ROUTE_V1_COMPANY_OPTION_AUTO_PRUNE, middleware.SessionHandler, controllers.Option.SetCompanyAutoPrune).
		// branding, the state and image reads are public so the pre login screen
		// can render a custom logo and side image before authentication
		GET(ROUTE_V1_BRANDING, controllers.Branding.GetState).
		GET(ROUTE_V1_BRANDING_IMAGE_SLOT, controllers.Branding.GetImage).
		POST(ROUTE_V1_BRANDING_IMAGE_SLOT, middleware.SessionHandler, controllers.Branding.Upload).
		DELETE(ROUTE_V1_BRANDING_IMAGE_SLOT, middleware.SessionHandler, controllers.Branding.Reset).
		POST(ROUTE_V1_BRANDING_DISPLAY_SLOT, middleware.SessionHandler, controllers.Branding.SetDisplay).
		POST(ROUTE_V1_BRANDING_SIDE_VISIBLE, middleware.SessionHandler, controllers.Branding.SetSideImageVisibility).
		// domain
		GET(ROUTE_V1_DOMAIN, middleware.SessionHandler, controllers.Domain.GetAll).
		GET(ROUTE_V1_DOMAIN_SUBSET, middleware.SessionHandler, controllers.Domain.GetAllOverview).
		GET(ROUTE_V1_DOMAIN_SUBSET_NO_PROXIES, middleware.SessionHandler, controllers.Domain.GetAllOverviewWithoutProxies).
		GET(ROUTE_V1_DOMAIN_ID, middleware.SessionHandler, controllers.Domain.GetByID).
		GET(ROUTE_V1_DOMAIN_NAME, middleware.SessionHandler, controllers.Domain.GetByName).
		POST(ROUTE_V1_DOMAIN, middleware.SessionHandler, controllers.Domain.Create).
		POST(ROUTE_V1_DOMAIN_ID, middleware.SessionHandler, controllers.Domain.UpdateByID).
		DELETE(ROUTE_V1_DOMAIN_ID, middleware.SessionHandler, controllers.Domain.DeleteByID).
		// recipient
		GET(ROUTE_V1_RECIPIENT, middleware.SessionHandler, controllers.Recipient.GetAll).
		GET(ROUTE_V1_RECIPIENT_ID, middleware.SessionHandler, controllers.Recipient.GetByID).
		GET(ROUTE_V1_RECIPIENT_ID_EVENTS, middleware.SessionHandler, controllers.Recipient.GetCampaignEvents).
		GET(ROUTE_V1_RECIPIENT_ID_STATS, middleware.SessionHandler, controllers.Recipient.GetStatsByID).
		POST(ROUTE_V1_RECIPIENT, middleware.SessionHandler, controllers.Recipient.Create).
		POST(ROUTE_V1_RECIPIENT_IMPORT, middleware.SessionHandler, controllers.Recipient.Import).
		// the export reads every campaign and program event of the recipient,
		// ExtendedTimeout required for a recipient with a long history
		GET(ROUTE_V1_RECIPIENT_EXPORT, middleware.ExtendedTimeout(10*time.Minute), middleware.SessionHandler, controllers.Recipient.Export).
		PATCH(ROUTE_V1_RECIPIENT_ID, middleware.SessionHandler, controllers.Recipient.UpdateByID).
		DELETE(ROUTE_V1_RECIPIENT_ID, middleware.SessionHandler, controllers.Recipient.DeleteByID).
		GET(ROUTE_V1_RECIPIENT_REPEAT_OFFENDERS, middleware.SessionHandler, controllers.Recipient.GetRepeatOffenderCount).
		GET(ROUTE_V1_RECIPIENT_ORPHANED, middleware.SessionHandler, controllers.Recipient.GetOrphaned).
		DELETE(ROUTE_V1_RECIPIENT_ORPHANED_DELETE, middleware.SessionHandler, controllers.Recipient.DeleteAllOrphaned).
		// recipient group
		GET(ROUTE_V1_RECIPIENT_GROUP, middleware.SessionHandler, controllers.RecipientGroup.GetAll).
		GET(ROUTE_V1_RECIPIENT_GROUP_FIELD_VALUES, middleware.SessionHandler, controllers.RecipientGroup.GetFieldValues).
		GET(ROUTE_V1_RECIPIENT_GROUP_ID, middleware.SessionHandler, controllers.RecipientGroup.GetByID).
		GET(ROUTE_V1_RECIPIENT_GROUP_RECIPIENTS, middleware.SessionHandler, controllers.RecipientGroup.GetRecipientsByGroupID).
		POST(ROUTE_V1_RECIPIENT_GROUP_RECIPIENTS, middleware.SessionHandler, controllers.RecipientGroup.AddRecipients).
		DELETE(ROUTE_V1_RECIPIENT_GROUP_RECIPIENTS, middleware.SessionHandler, controllers.RecipientGroup.RemoveRecipients).
		POST(ROUTE_V1_RECIPIENT_GROUP, middleware.SessionHandler, controllers.RecipientGroup.Create).
		PATCH(ROUTE_V1_RECIPIENT_GROUP_ID, middleware.SessionHandler, controllers.RecipientGroup.UpdateByID).
		PUT(ROUTE_V1_RECIPIENT_GROUP_ID_IMPORT, middleware.SessionHandler, controllers.RecipientGroup.Import).
		// a group delete marks the group and finishes in the background
		DELETE(ROUTE_V1_RECIPIENT_GROUP_ID, middleware.SessionHandler, controllers.RecipientGroup.DeleteByID).
		// page
		GET(ROUTE_V1_PAGE, middleware.SessionHandler, controllers.Page.GetAll).
		GET(ROUTE_V1_PAGE_OVERVIEW, middleware.SessionHandler, controllers.Page.GetOverview).
		GET(ROUTE_V1_PAGE_ID, middleware.SessionHandler, controllers.Page.GetByID).
		Any(ROUTE_V1_PAGE_CONTENT_ID, middleware.SessionHandler, controllers.Page.GetContentByID).
		POST(ROUTE_V1_PAGE, middleware.SessionHandler, controllers.Page.Create).
		PATCH(ROUTE_V1_PAGE_ID, middleware.SessionHandler, controllers.Page.UpdateByID).
		DELETE(ROUTE_V1_PAGE_ID, middleware.SessionHandler, controllers.Page.DeleteByID).
		// content registry consumer
		GET(ROUTE_V1_REGISTRY, middleware.SessionHandler, controllers.ContentRegistry.ListRegistries).
		POST(ROUTE_V1_REGISTRY, middleware.SessionHandler, controllers.ContentRegistry.AddRegistry).
		POST(ROUTE_V1_REGISTRY_INSTALL, middleware.ExtendedTimeout(10*time.Minute), middleware.SessionHandler, controllers.ContentRegistry.Install).
		GET(ROUTE_V1_REGISTRY_PACKAGES, middleware.SessionHandler, controllers.ContentRegistry.Browse).
		GET(ROUTE_V1_REGISTRY_PACKAGE, middleware.SessionHandler, controllers.ContentRegistry.Inspect).
		GET(ROUTE_V1_REGISTRY_PLAN, middleware.ExtendedTimeout(5*time.Minute), middleware.SessionHandler, controllers.ContentRegistry.InstallPlan).
		GET(ROUTE_V1_REGISTRY_PREVIEW, middleware.SessionHandler, controllers.ContentRegistry.PreviewImage).
		GET(ROUTE_V1_REGISTRY_STATUS, middleware.SessionHandler, controllers.ContentRegistry.RegistryStatus).
		PATCH(ROUTE_V1_REGISTRY_ID, middleware.SessionHandler, controllers.ContentRegistry.UpdateRegistry).
		DELETE(ROUTE_V1_REGISTRY_ID, middleware.SessionHandler, controllers.ContentRegistry.DeleteRegistry).
		GET(ROUTE_V1_INSTALLED, middleware.SessionHandler, controllers.ContentRegistry.InstalledList).
		GET(ROUTE_V1_INSTALLED_RESOURCES, middleware.SessionHandler, controllers.ContentRegistry.InstalledResources).
		POST(ROUTE_V1_INSTALLED_ID_UPDATE, middleware.ExtendedTimeout(10*time.Minute), middleware.SessionHandler, controllers.ContentRegistry.InstalledUpdate).
		GET(ROUTE_V1_INSTALLED_ID_PREVIEW, middleware.SessionHandler, controllers.ContentRegistry.InstalledUninstallPreview).
		DELETE(ROUTE_V1_INSTALLED_ID, middleware.ExtendedTimeout(10*time.Minute), middleware.SessionHandler, controllers.ContentRegistry.InstalledRemove).
		// proxy
		GET(ROUTE_V1_PROXY, middleware.SessionHandler, controllers.Proxy.GetAll).
		GET(ROUTE_V1_PROXY_OVERVIEW, middleware.SessionHandler, controllers.Proxy.GetOverview).
		GET(ROUTE_V1_PROXY_ID, middleware.SessionHandler, controllers.Proxy.GetByID).
		POST(ROUTE_V1_PROXY, middleware.SessionHandler, controllers.Proxy.Create).
		PATCH(ROUTE_V1_PROXY_ID, middleware.SessionHandler, controllers.Proxy.UpdateByID).
		DELETE(ROUTE_V1_PROXY_ID, middleware.SessionHandler, controllers.Proxy.DeleteByID).
		// ip allow list
		GET(ROUTE_V1_IP_ALLOW_LIST_PROXY_CONFIG, middleware.SessionHandler, controllers.IPAllowList.GetEntriesForProxyConfig).
		DELETE(ROUTE_V1_IP_ALLOW_LIST_CLEAR_PROXY_CONFIG, middleware.SessionHandler, controllers.IPAllowList.ClearForProxyConfig).
		// smtp configuration
		GET(ROUTE_V1_SMTP_CONFIGURATION, middleware.SessionHandler, controllers.SMTPConfiguration.GetAll).
		GET(ROUTE_V1_SMTP_CONFIGURATION_ID, middleware.SessionHandler, controllers.SMTPConfiguration.GetByID).
		POST(ROUTE_V1_SMTP_CONFIGURATION, middleware.SessionHandler, controllers.SMTPConfiguration.Create).
		POST(ROUTE_V1_SMTP_CONFIGURATION_ID_TEST_EMAIL, middleware.SessionHandler, controllers.SMTPConfiguration.TestEmail).
		PATCH(ROUTE_V1_SMTP_CONFIGURATION_ID, middleware.SessionHandler, controllers.SMTPConfiguration.UpdateByID).
		DELETE(ROUTE_V1_SMTP_CONFIGURATION_ID, middleware.SessionHandler, controllers.SMTPConfiguration.DeleteByID).
		// smtp configuration headers
		PATCH(ROUTE_V1_SMTP_CONFIGURATION_HEADERS, middleware.SessionHandler, controllers.SMTPConfiguration.AddHeader).
		DELETE(ROUTE_V1_SMTP_HEADER_ID, middleware.SessionHandler, controllers.SMTPConfiguration.RemoveHeader).
		// oauth providers
		GET(ROUTE_V1_OAUTH_PROVIDER, middleware.SessionHandler, controllers.OAuthProvider.GetAll).
		GET(ROUTE_V1_OAUTH_PROVIDER_ID, middleware.SessionHandler, controllers.OAuthProvider.GetByID).
		POST(ROUTE_V1_OAUTH_PROVIDER, middleware.SessionHandler, controllers.OAuthProvider.Create).
		PATCH(ROUTE_V1_OAUTH_PROVIDER_ID, middleware.SessionHandler, controllers.OAuthProvider.UpdateByID).
		DELETE(ROUTE_V1_OAUTH_PROVIDER_ID, middleware.SessionHandler, controllers.OAuthProvider.DeleteByID).
		POST(ROUTE_V1_OAUTH_PROVIDER_REMOVE_AUTH, middleware.SessionHandler, controllers.OAuthProvider.RemoveAuthorization).
		GET(ROUTE_V1_OAUTH_AUTHORIZE, middleware.SessionHandler, controllers.OAuthProvider.GetAuthorizationURL).
		GET(ROUTE_V1_OAUTH_AUTHORIZE_STATUS, middleware.SessionHandler, controllers.OAuthProvider.GetAuthorizationStatus).
		GET(ROUTE_V1_OAUTH_CALLBACK, middleware.SSOCallbackRateLimiter, controllers.OAuthProvider.HandleCallback).
		POST(ROUTE_V1_OAUTH_IMPORT_TOKENS, middleware.SessionHandler, controllers.OAuthProvider.ImportAuthorizedTokens).
		GET(ROUTE_V1_OAUTH_EXPORT_TOKENS, middleware.SessionHandler, controllers.OAuthProvider.ExportAuthorizedTokens).
		// emails
		GET(ROUTE_V1_EMAIL, middleware.SessionHandler, controllers.Email.GetAll).
		GET(ROUTE_V1_EMAIL_OVERVIEW, middleware.SessionHandler, controllers.Email.GetOverviews).
		GET(ROUTE_V1_EMAIL_ID, middleware.SessionHandler, controllers.Email.GetByID).
		GET(ROUTE_V1_EMAIL_CONTENT_ID, middleware.SessionHandler, controllers.Email.GetContentByID).
		POST(ROUTE_V1_EMAIL_SEND_TEST, middleware.SessionHandler, controllers.Email.SendTestEmail).
		POST(ROUTE_V1_EMAIL, middleware.SessionHandler, controllers.Email.Create).
		// TODO PATCH
		POST(ROUTE_V1_EMAIL_ID, middleware.SessionHandler, controllers.Email.UpdateByID).
		DELETE(ROUTE_V1_EMAIL_ID, middleware.SessionHandler, controllers.Email.DeleteByID).
		// email attachments
		POST(ROUTE_V1_EMAIL_ATTACHMENT, middleware.SessionHandler, controllers.Email.AddAttachments).
		DELETE(ROUTE_V1_EMAIL_ATTACHMENT, middleware.SessionHandler, controllers.Email.RemoveAttachment).
		// campaign templates
		GET(ROUTE_V1_CAMPAIGN_TEMPLATE, middleware.SessionHandler, controllers.CampaignTemplate.GetAll).
		GET(ROUTE_v1_CAMPAIGN_TEMPLATE_ID, middleware.SessionHandler, controllers.CampaignTemplate.GetByID).
		GET(ROUTE_V1_CAMPAIGN_TEMPLATE_ALLOW_LISTING, middleware.SessionHandler, controllers.AllowListing.GetByTemplateID).
		// TODO PATCH
		POST(ROUTE_V1_CAMPAIGN_TEMPLATE, middleware.SessionHandler, controllers.CampaignTemplate.Create).
		POST(ROUTE_v1_CAMPAIGN_TEMPLATE_ID, middleware.SessionHandler, controllers.CampaignTemplate.UpdateByID).
		DELETE(ROUTE_v1_CAMPAIGN_TEMPLATE_ID, middleware.SessionHandler, controllers.CampaignTemplate.DeleteByID).
		// campaigns
		GET(ROUTE_V1_CAMPAIGN, middleware.SessionHandler, controllers.Campaign.GetAll).
		GET(ROUTE_V1_CAMPAIGN_CALENDAR, middleware.SessionHandler, controllers.Campaign.GetAllWithinDates).
		GET(ROUTE_V1_CAMPAIGN_ACTIVE, middleware.SessionHandler, controllers.Campaign.GetAllActive).
		GET(ROUTE_V1_CAMPAIGN_UPCOMING, middleware.SessionHandler, controllers.Campaign.GetAllUpcoming).
		GET(ROUTE_V1_CAMPAIGN_FINISHED, middleware.SessionHandler, controllers.Campaign.GetAllFinished).
		GET(ROUTE_V1_CAMPAIGN_EVENT_NAMES, middleware.SessionHandler, controllers.Campaign.GetAllEventTypes).
		GET(ROUTE_V1_CAMPAIGN_ALL_EVENTS, middleware.SessionHandler, controllers.Campaign.GetAllEvents).
		GET(ROUTE_V1_CAMPAIGN_EVENTS, middleware.SessionHandler, controllers.Campaign.GetEventsByCampaignID).
		DELETE(ROUTE_V1_CAMPAIGN_EVENT_ID, middleware.SessionHandler, controllers.Campaign.DeleteEventByID).
		GET(ROUTE_V1_CAMPAIGN_STATS, middleware.SessionHandler, controllers.Campaign.GetStats).
		GET(ROUTE_V1_CAMPAIGN_RESULT_STATS, middleware.SessionHandler, controllers.Campaign.GetResultStats).
		GET(ROUTE_V1_CAMPAIGN_GROUPED_STATS, middleware.SessionHandler, controllers.Campaign.GetGroupedResultStats).
		GET(ROUTE_V1_CAMPAIGN_HAS_GROUP_DATA, middleware.SessionHandler, controllers.Campaign.GetHasGroupData).
		GET(ROUTE_V1_CAMPAIGN_STATS_ID, middleware.SessionHandler, controllers.Campaign.GetCampaignStats).
		GET(ROUTE_V1_CAMPAIGN_STATS_ALL, middleware.SessionHandler, controllers.Campaign.GetAllCampaignStats).
		POST(ROUTE_V1_CAMPAIGN_STATS_CREATE, middleware.SessionHandler, controllers.Campaign.CreateCampaignStats).
		GET(ROUTE_V1_CAMPAIGN_STATS_MANUAL, middleware.SessionHandler, controllers.Campaign.GetManualCampaignStats).
		PUT(ROUTE_V1_CAMPAIGN_STATS_UPDATE, middleware.SessionHandler, controllers.Campaign.UpdateCampaignStats).
		DELETE(ROUTE_V1_CAMPAIGN_STATS_DELETE, middleware.SessionHandler, controllers.Campaign.DeleteCampaignStatsManual).
		GET(ROUTE_V1_CAMPAIGN_ID, middleware.SessionHandler, controllers.Campaign.GetByID).
		GET(ROUTE_V1_CAMPAIGN_ALLOW_LISTING, middleware.SessionHandler, controllers.AllowListing.GetByCampaignID).
		GET(ROUTE_V1_CAMPAIGN_NAME, middleware.SessionHandler, controllers.Campaign.GetByName).
		POST(ROUTE_V1_CAMPAIGN, middleware.SessionHandler, controllers.Campaign.Create).
		// TODO PATCH
		POST(ROUTE_V1_CAMPAIGN_ID, middleware.SessionHandler, controllers.Campaign.UpdateByID).
		POST(ROUTE_V1_CAMPAIGN_CLOSE, middleware.SessionHandler, controllers.Campaign.CloseCampaignByID).
		POST(ROUTE_V1_CAMPAIGN_PAUSE, middleware.SessionHandler, controllers.Campaign.PauseCampaignByID).
		POST(ROUTE_V1_CAMPAIGN_RESUME, middleware.SessionHandler, controllers.Campaign.ResumeCampaignByID).
		GET(ROUTE_V1_CAMPAIGN_EXPORT_EVENTS, middleware.SessionHandler, controllers.Campaign.ExportEventsAsCSV).
		GET(ROUTE_V1_CAMPAIGN_EXPORT_SUBMISSIONS, middleware.SessionHandler, controllers.Campaign.ExportSubmissionsAsCSV).
		// a reported CSV of a large campaign matches many rows, ExtendedTimeout required
		POST(ROUTE_V1_CAMPAIGN_UPLOAD_REPORTED, middleware.ExtendedTimeout(10*time.Minute), middleware.SessionHandler, controllers.Campaign.UploadReportedCSV).
		// anonymizing writes every recipient of the campaign, ExtendedTimeout
		// required for large campaigns
		POST(ROUTE_V1_CAMPAIGN_ANONYMIZE, middleware.ExtendedTimeout(10*time.Minute), middleware.SessionHandler, controllers.Campaign.AnonymizeByID).
		POST(ROUTE_V1_CAMPAIGN_ANONYMIZE_DATA, middleware.SessionHandler, controllers.Campaign.AnonymizeDataByID).
		POST(ROUTE_V1_CAMPAIGN_ANONYMIZE_SCHEDULE, middleware.SessionHandler, controllers.Campaign.ScheduleAnonymizeByID).
		POST(ROUTE_V1_CAMPAIGN_ANONYMIZE_DATA_SCHED, middleware.SessionHandler, controllers.Campaign.ScheduleDataAnonymizeByID).
		DELETE(ROUTE_V1_CAMPAIGN_DEVICE_CODES, middleware.SessionHandler, controllers.Campaign.DeleteDeviceCodesByCampaignID).
		DELETE(ROUTE_V1_CAMPAIGN_ID, middleware.SessionHandler, controllers.Campaign.DeleteByID).
		// programs
		GET(ROUTE_V1_PROGRAM, middleware.SessionHandler, controllers.Program.GetAll).
		GET(ROUTE_V1_PROGRAM_EVENTS, middleware.SessionHandler, controllers.Program.GetEvents).
		GET(ROUTE_V1_PROGRAM_TIMELINE, middleware.SessionHandler, controllers.Program.GetTimeline).
		GET(ROUTE_V1_PROGRAM_RESULTS, middleware.SessionHandler, controllers.Program.GetResults).
		GET(ROUTE_V1_PROGRAM_RESULT_GROUPS, middleware.SessionHandler, controllers.Program.GetResultGroups).
		GET(ROUTE_V1_PROGRAM_RECIPIENTS, middleware.SessionHandler, controllers.Program.GetRecipients).
		GET(ROUTE_V1_PROGRAM_RECIPIENT_PLAN, middleware.SessionHandler, controllers.Program.GetRecipientSchedule).
		// the export of a large program reads every send, ExtendedTimeout required
		GET(ROUTE_V1_PROGRAM_EXPORT, middleware.ExtendedTimeout(10*time.Minute), middleware.SessionHandler, controllers.Program.ExportCSV).
		// program PDF report, ExtendedTimeout required for headless browser rendering
		GET(ROUTE_V1_PROGRAM_REPORT, middleware.ExtendedTimeout(3*time.Minute), middleware.SessionHandler, controllers.Program.ReportPDF).
		// a reported CSV of a large program matches many sends, ExtendedTimeout required
		POST(ROUTE_V1_PROGRAM_REPORTED, middleware.ExtendedTimeout(10*time.Minute), middleware.SessionHandler, controllers.Program.UploadReportedCSV).
		GET(ROUTE_V1_RECIPIENT_PROGRAMS, middleware.SessionHandler, controllers.Program.GetRecipientPrograms).
		GET(ROUTE_V1_PROGRAM_REPORT_DELIVERY, middleware.SessionHandler, controllers.Program.GetReportDeliveryStatus).
		GET(ROUTE_V1_PROGRAM_STATISTICS, middleware.SessionHandler, controllers.Program.GetStats).
		GET(ROUTE_V1_PROGRAM_CALENDAR, middleware.SessionHandler, controllers.Program.GetCalendar).
		GET(ROUTE_V1_PROGRAM_ID, middleware.SessionHandler, controllers.Program.GetByID).
		GET(ROUTE_V1_PROGRAM_ALLOW_LISTING, middleware.SessionHandler, controllers.AllowListing.GetByProgramID).
		// create enrolls the audience and update plans the sends again,
		// ExtendedTimeout required for large programs
		POST(ROUTE_V1_PROGRAM, middleware.ExtendedTimeout(10*time.Minute), middleware.SessionHandler, controllers.Program.Create).
		POST(ROUTE_V1_PROGRAM_AUDIENCE, middleware.SessionHandler, controllers.Program.CountAudience).
		POST(ROUTE_V1_PROGRAM_ID, middleware.ExtendedTimeout(10*time.Minute), middleware.SessionHandler, controllers.Program.UpdateByID).
		POST(ROUTE_V1_PROGRAM_PAUSE, middleware.SessionHandler, controllers.Program.Pause).
		// resume, start and close check and mark the program, the work that
		// grows with the program runs in the background
		POST(ROUTE_V1_PROGRAM_RESUME, middleware.SessionHandler, controllers.Program.Resume).
		POST(ROUTE_V1_PROGRAM_START, middleware.SessionHandler, controllers.Program.Start).
		POST(ROUTE_V1_PROGRAM_CLONE, middleware.SessionHandler, controllers.Program.Clone).
		POST(ROUTE_V1_PROGRAM_CLOSE, middleware.SessionHandler, controllers.Program.Close).
		// anonymize checks the program and runs in the background
		POST(ROUTE_V1_PROGRAM_ANONYMIZE, middleware.SessionHandler, controllers.Program.Anonymize).
		POST(ROUTE_V1_PROGRAM_ANONYMIZE_DATA, middleware.SessionHandler, controllers.Program.AnonymizeData).
		DELETE(ROUTE_V1_PROGRAM_ID, middleware.SessionHandler, controllers.Program.DeleteByID).
		// campaign PDF report, ExtendedTimeout required for headless browser rendering
		GET(ROUTE_V1_CAMPAIGN_REPORT, middleware.ExtendedTimeout(3*time.Minute), middleware.SessionHandler, controllers.ReportTemplate.GeneratePDFByCampaignID).
		// report templates
		GET(ROUTE_V1_REPORT_TEMPLATE, middleware.SessionHandler, controllers.ReportTemplate.GetAll).
		POST(ROUTE_V1_REPORT_TEMPLATE, middleware.SessionHandler, controllers.ReportTemplate.Create).
		GET(ROUTE_V1_REPORT_TEMPLATE_DEFAULT, middleware.SessionHandler, controllers.ReportTemplate.GetDefault).
		POST(ROUTE_V1_REPORT_TEMPLATE_PREVIEW, middleware.ExtendedTimeout(3*time.Minute), middleware.SessionHandler, controllers.ReportTemplate.PreviewPDF).
		GET(ROUTE_V1_REPORT_TEMPLATE_ID, middleware.SessionHandler, controllers.ReportTemplate.GetByID).
		PATCH(ROUTE_V1_REPORT_TEMPLATE_ID, middleware.SessionHandler, controllers.ReportTemplate.UpdateByID).
		DELETE(ROUTE_V1_REPORT_TEMPLATE_ID, middleware.SessionHandler, controllers.ReportTemplate.DeleteByID).
		DELETE(ROUTE_V1_REPORT_PDF_BROWSER_CACHE, middleware.SessionHandler, controllers.ReportTemplate.WipeBrowserCache).
		// campaign-recipient
		GET(ROUTE_V1_CAMPAIGN_RECIPIENTS, middleware.SessionHandler, controllers.Campaign.GetRecipientsByCampaignID).
		GET(ROUTE_V1_CAMPAIGN_RECIPIENT_EMAIL, middleware.SessionHandler, controllers.Campaign.GetCampaignEmail).
		GET(ROUTE_V1_CAMPAIGN_RECIPIENT_URL, middleware.SessionHandler, controllers.Campaign.GetCampaignURL).
		POST(ROUTE_V1_CAMPAIGN_RECIPIENT_SET_SENT, middleware.SessionHandler, controllers.Campaign.SetSentAtByCampaignRecipientID).
		PUT(ROUTE_V1_CAMPAIGN_RECIPIENT_LURE_CODE, middleware.SessionHandler, controllers.Campaign.SetLureCode).
		POST(ROUTE_V1_CAMPAIGN_RECIPIENT_SEND_EMAIL, middleware.SessionHandler, controllers.Campaign.SendEmailByCampaignRecipientID).
		// asset
		GET(ROUTE_V1_ASSET_DOMAIN_VIEW, middleware.SessionHandler, controllers.Asset.GetContentByID).
		GET(ROUTE_V1_ASSET_ID, middleware.SessionHandler, controllers.Asset.GetByID).
		PATCH(ROUTE_V1_ASSET_ID, middleware.SessionHandler, controllers.Asset.UpdateByID).
		GET(ROUTE_V1_ASSET_ID_CONTENT, middleware.SessionHandler, controllers.Asset.GetEditableContentByID).
		PUT(ROUTE_V1_ASSET_ID_CONTENT, middleware.SessionHandler, controllers.Asset.SaveContentByID).
		PATCH(ROUTE_V1_ASSET_ID_MOVE, middleware.SessionHandler, controllers.Asset.MoveByID).
		POST(ROUTE_V1_ASSET_ID_FILE, middleware.SessionHandler, controllers.Asset.ReplaceFileByID).
		PATCH(ROUTE_V1_ASSET_ID_HEADER, middleware.SessionHandler, controllers.Asset.AddHeader).
		DELETE(ROUTE_V1_ASSET_HEADER_ID, middleware.SessionHandler, controllers.Asset.RemoveHeader).
		PUT(ROUTE_V1_ASSET_ID_ALLOW_DENY, middleware.SessionHandler, controllers.Asset.SetAllowDeny).
		GET(ROUTE_V1_ASSET_DOMAIN_CONTEXT, middleware.SessionHandler, controllers.Asset.GetAllForContext).
		GET(ROUTE_V1_ASSET_GLOBAL_CONTEXT, middleware.SessionHandler, controllers.Asset.GetAllForContext).
		POST(ROUTE_V1_ASSET, middleware.SessionHandler, controllers.Asset.Create).
		DELETE(ROUTE_V1_ASSET_ID, middleware.SessionHandler, controllers.Asset.RemoveByID).
		// attachments
		POST(ROUTE_V1_ATTACHMENT, middleware.SessionHandler, controllers.Attachment.Create).
		GET(ROUTE_V1_ATTACHMENT_ID, middleware.SessionHandler, controllers.Attachment.GetByID).
		GET(ROUTE_V1_ATTACHMENT_ID_CONTENT, middleware.SessionHandler, controllers.Attachment.GetContentByID).
		GET(ROUTE_V1_ATTACHMENT, middleware.SessionHandler, controllers.Attachment.GetAllForContext).
		PATCH(ROUTE_V1_ATTACHMENT_ID, middleware.SessionHandler, controllers.Attachment.UpdateByID).
		DELETE(ROUTE_V1_ATTACHMENT_ID, middleware.SessionHandler, controllers.Attachment.RemoveByID).
		// api sender
		GET(ROUTE_V1_API_SENDER, middleware.SessionHandler, controllers.APISender.GetAll).
		GET(ROUTE_V1_API_SENDER_OVERVIEW, middleware.SessionHandler, controllers.APISender.GetAllOverview).
		GET(ROUTE_V1_API_SENDER_ID, middleware.SessionHandler, controllers.APISender.GetByID).
		POST(ROUTE_V1_API_SENDER, middleware.SessionHandler, controllers.APISender.Create).
		PATCH(ROUTE_V1_API_SENDER_ID, middleware.SessionHandler, controllers.APISender.UpdateByID).
		POST(ROUTE_V1_API_SENDER_ID_TEST, middleware.SessionHandler, controllers.APISender.SendTest).
		DELETE(ROUTE_V1_API_SENDER_ID, middleware.SessionHandler, controllers.APISender.DeleteByID).
		// allow deny
		GET(ROUTE_V1_ALLOW_DENY, middleware.SessionHandler, controllers.AllowDeny.GetAll).
		GET(ROUTE_V1_ALLOW_DENY_OVERVIEW, middleware.SessionHandler, controllers.AllowDeny.GetAllOverview).
		GET(ROUTE_V1_ALLOW_DENY_ID, middleware.SessionHandler, controllers.AllowDeny.GetByID).
		POST(ROUTE_V1_ALLOW_DENY, middleware.SessionHandler, controllers.AllowDeny.Create).
		PATCH(ROUTE_V1_ALLOW_DENY_ID, middleware.SessionHandler, controllers.AllowDeny.UpdateByID).
		DELETE(ROUTE_V1_ALLOW_DENY_ID, middleware.SessionHandler, controllers.AllowDeny.DeleteByID).
		// geoip
		GET(ROUTE_V1_GEOIP_METADATA, middleware.SessionHandler, controllers.GeoIP.GetMetadata).
		GET(ROUTE_V1_GEOIP_LOOKUP, middleware.SessionHandler, controllers.GeoIP.Lookup).
		// ip data packages (country + asn)
		GET(ROUTE_V1_IPDATA_STATUS, middleware.SessionHandler, controllers.IPData.Status).
		POST(ROUTE_V1_IPDATA_PACKAGE_DOWNLOAD, middleware.SessionHandler, controllers.IPData.Download).
		DELETE(ROUTE_V1_IPDATA_PACKAGE_KIND, middleware.SessionHandler, controllers.IPData.Remove).
		GET(ROUTE_V1_IPDATA_ASN_SEARCH, middleware.SessionHandler, controllers.IPData.SearchASN).
		POST(ROUTE_V1_IPDATA_ASN_RESOLVE, middleware.SessionHandler, controllers.IPData.ResolveASNs).
		GET(ROUTE_V1_IPDATA_ASN_LOOKUP, middleware.SessionHandler, controllers.IPData.LookupASN).
		// web hooks
		GET(ROUTE_V1_WEBHOOK, middleware.SessionHandler, controllers.Webhook.GetAll).
		GET(ROUTE_V1_WEBHOOK_ID, middleware.SessionHandler, controllers.Webhook.GetByID).
		POST(ROUTE_V1_WEBHOOK, middleware.SessionHandler, controllers.Webhook.Create).
		PATCH(ROUTE_V1_WEBHOOK_ID, middleware.SessionHandler, controllers.Webhook.UpdateByID).
		DELETE(ROUTE_V1_WEBHOOK_ID, middleware.SessionHandler, controllers.Webhook.DeleteByID).
		POST(ROUTE_V1_WEBHOOK_ID_TEST, middleware.SessionHandler, controllers.Webhook.SendTest).
		// resource tags
		GET(ROUTE_V1_RESOURCE_TAG, middleware.SessionHandler, controllers.ResourceTag.Get).
		GET(ROUTE_V1_RESOURCE_TAG_NAMES, middleware.SessionHandler, controllers.ResourceTag.Names).
		PUT(ROUTE_V1_RESOURCE_TAG_ID, middleware.SessionHandler, controllers.ResourceTag.Set).
		GET(ROUTE_V1_TAG_COLOR, middleware.SessionHandler, controllers.ResourceTag.Colors).
		PUT(ROUTE_V1_TAG_COLOR, middleware.SessionHandler, controllers.ResourceTag.SetColor).
		// scripts
		GET(ROUTE_V1_SCRIPT, middleware.SessionHandler, controllers.Script.GetAll).
		GET(ROUTE_V1_SCRIPT_ID, middleware.SessionHandler, controllers.Script.GetByID).
		POST(ROUTE_V1_SCRIPT, middleware.SessionHandler, controllers.Script.Create).
		POST(ROUTE_V1_SCRIPT_TEST, middleware.SessionHandler, controllers.Script.Test).
		PATCH(ROUTE_V1_SCRIPT_ID, middleware.SessionHandler, controllers.Script.UpdateByID).
		DELETE(ROUTE_V1_SCRIPT_ID, middleware.SessionHandler, controllers.Script.DeleteByID).
		// identifiers
		GET(ROUTE_V1_IDENTIFIER, middleware.SessionHandler, controllers.Identifier.GetAll).
		// version
		GET(ROUTE_V1_VERSION, middleware.SessionHandler, controllers.Version.Get).
		// update
		GET(ROUTE_V1_UPDATE, middleware.SessionHandler, controllers.Update.GetUpdateDetails).
		POST(ROUTE_V1_UPDATE, middleware.ExtendedTimeout(3*time.Minute), middleware.SessionHandler, controllers.Update.RunUpdate).
		// backup
		POST(ROUTE_V1_BACKUP_CREATE, middleware.SessionHandler, controllers.Backup.CreateBackup).
		GET(ROUTE_V1_BACKUP_LIST, middleware.SessionHandler, controllers.Backup.ListBackups).
		GET(ROUTE_V1_BACKUP_DOWNLOAD, middleware.SessionHandler, controllers.Backup.DownloadBackup).
		DELETE(ROUTE_V1_BACKUP_CLEAR, middleware.SessionHandler, controllers.Backup.ClearBackups).
		// import
		POST(ROUTE_V1_IMPORT, middleware.SessionHandler, controllers.Import.Import).
		// remote browser
		GET(ROUTE_V1_REMOTE_BROWSER, middleware.SessionHandler, controllers.RemoteBrowser.GetAll).
		GET(ROUTE_V1_REMOTE_BROWSER_OVERVIEW, middleware.SessionHandler, controllers.RemoteBrowser.GetOverview).
		GET(ROUTE_V1_REMOTE_BROWSER_ID, middleware.SessionHandler, controllers.RemoteBrowser.GetByID).
		POST(ROUTE_V1_REMOTE_BROWSER, middleware.SessionHandler, controllers.RemoteBrowser.Create).
		PATCH(ROUTE_V1_REMOTE_BROWSER_ID, middleware.SessionHandler, controllers.RemoteBrowser.UpdateByID).
		DELETE(ROUTE_V1_REMOTE_BROWSER_ID, middleware.SessionHandler, controllers.RemoteBrowser.DeleteByID).
		GET(ROUTE_V1_REMOTE_BROWSER_ID_RUN, middleware.SessionHandler, controllers.RemoteBrowser.RunByID).
		GET(ROUTE_V1_REMOTE_BROWSER_LIVE, middleware.SessionHandler, controllers.RemoteBrowser.ListLiveSessions).
		DELETE(ROUTE_V1_REMOTE_BROWSER_LIVE_CRID, middleware.SessionHandler, controllers.RemoteBrowser.CloseLiveSession).
		GET(ROUTE_V1_REMOTE_BROWSER_LIVE_STREAM, middleware.SessionHandler, controllers.RemoteBrowser.StreamLiveSession)

	return r
}

func (a *administrationServer) handleTLSCertificate(
	conf *config.Config,
) error {
	certExists := true
	if _, err := os.Stat(conf.TLSCertPath()); err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		certExists = false
	}

	// Never overwrite a certificate that is already present. With tls_auto
	// false it may be one an operator supplied, and regenerating would destroy
	// it. A self signed certificate the app created earlier is kept too. Only
	// create one when none is present so the admin interface still comes up on
	// first run.
	if certExists {
		a.logger.Debug("using existing certificate for administration server")
		// a certificate with no key cannot serve TLS, but we still do not touch
		// the certificate file so an operator certificate is never destroyed
		if _, err := os.Stat(conf.TLSKeyPath()); err != nil && os.IsNotExist(err) {
			a.logger.Warnw(
				"administration certificate present but key file missing, leaving the certificate untouched",
				"cert", conf.TLSCertPath(),
				"key", conf.TLSKeyPath(),
			)
		}
		return nil
	}

	// determine hostnames to include in the certificate
	hostnames := []string{}
	if h := conf.TLSHost(); len(h) > 0 {
		hostnames = append(hostnames, h)
	}
	// get the address from config
	if conf.AdminNetAddress() != "" {
		host, _, err := net.SplitHostPort(conf.AdminNetAddress())
		if err == nil && host != "" && host != "0.0.0.0" && host != "::" {
			hostnames = append(hostnames, host)
		}
	}

	// try to get all non-loopback IP addresses
	addrs, err := net.InterfaceAddrs()
	if err == nil {
		for _, addr := range addrs {
			if ipnet, ok := addr.(*net.IPNet); ok && !ipnet.IP.IsLoopback() {
				ip := ipnet.IP

				// skip private IPs (RFC 1918)
				if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
					continue
				}

				// only add public IPs to the certificate
				hostnames = append(hostnames, ip.String())
			}
		}
	}

	a.logger.Debug("creating self signed certificate for administration server")

	info := acme.NewInformationWithDefault()
	if len(hostnames) > 0 {
		info.CommonName = hostnames[0]
	}

	a.logger.Debugw("generating certificate with hostnames", "hostnames", hostnames)

	if err := acme.CreateSelfSignedCert(
		a.logger,
		info,
		hostnames,
		conf.TLSCertPath(),
		conf.TLSKeyPath(),
	); err != nil {
		return fmt.Errorf("failed to create self signed certificate: %s", err)
	}

	a.logger.Debugw(
		"saved self signed certificate for administration servers",
		"TLS certificate", conf.TLSCertPath(),
		"TLS key path", conf.TLSKeyPath(),
	)

	return nil
}

// LoadFrontend loads the frontend
// if this is a production build, the fronten will be embedded
// else the routes will be setup to load the frontend resources on every request
func (a *administrationServer) LoadFrontend(
	ln net.Listener,
) error {
	if build.Flags.Production {
		return a.loadEmbeddedFileSystem(
			ln,
		)
	}
	return a.loadPerRequestLoading()
}

// loadPerRequestLoading loads the frontend resources on every request
// this is only used in a dev enviroment using nodemon as is a
// backup if the current vite proxy stragegy does not work.
func (a *administrationServer) loadPerRequestLoading() error {
	a.router.GET("/", func(c *gin.Context) {
		c.File("./frontend/website/build/index.html")
	})
	// perform manual lookup for the frontend files on each request
	// build files might have been added or removed, so each request must
	// do a check if the file exists
	a.router.NoRoute(func(c *gin.Context) {
		// a.logger.Infow("serving frontend file", "path", c.Request.URL.Path)
		// check if the request url path exists in the root directory
		if _, err := os.Stat("./frontend/website/build" + c.Request.URL.Path); err == nil {
			c.File("./frontend/website/build" + c.Request.URL.Path)
			return
		}
		// if the path ends with / or does not have a file extension, then it should fallback to index.html as
		// it is a SPA path such as /company/foo/
		if c.Request.URL.Path[len(c.Request.URL.Path)-1:] == "/" || !strings.Contains(c.Request.URL.Path, ".") {
			c.File("./frontend/website/build/index.html")
		}
		// file not found - return 404
		c.AbortWithStatus(http.StatusNotFound)
	})
	return nil
}

func (a *administrationServer) loadEmbeddedFileSystem(
	ln net.Listener,
) error {
	_ = ln
	embedFS := frontend.GetEmbededFS()
	// make embedded .html work
	frontend.LoadHTMLFromEmbedFS(a.router, *embedFS, "build/*.html")
	// promote the SvelteKit csp meta tag to a response header so the whole
	// policy is delivered server side and nothing is left in the document. The
	// meta holds script-src with the build time script hash plus style-src and
	// the other resource directives; we add the directives a meta can not carry.
	// If the meta can not be read we leave index.html and its meta untouched.
	if policy, indexHTML, ok := frontend.ExtractCSPFromIndex(*embedFS, "build/index.html"); ok {
		a.spaIndexHTML = indexHTML
		a.spaCSP = policy + "; frame-ancestors 'none'; form-action 'self'"
	} else {
		a.logger.Warn("could not read csp meta from index.html, serving it unchanged")
	}
	// serve favicons only to authenticated users, unauthenticated requests get 404
	// so the file is not indexable by scanners probing common paths
	for _, faviconPath := range []string{"/favicon.ico", "/favicon.png"} {
		fp := faviconPath
		a.router.GET(fp, a.softSessionHandler, func(c *gin.Context) {
			name := fp[1:] // strip leading /
			c.FileFromFS("build/"+name, http.FS(*embedFS))
		})
	}
	rootDir, err := embedFS.ReadDir("build")
	if err != nil {
		return errs.Wrap(err)
	}
	for _, entry := range rootDir {
		path := entry.Name()
		// add root files
		if !entry.IsDir() {
			// special case for the frontpage
			if path == "index.html" {
				a.router.GET("/", a.serveIndex)
				continue
			}
			// skip favicons, registered separately with session gating
			if path == "favicon.png" || path == "favicon.ico" {
				continue
			}
			// any file in the root folder gets server as a file
			a.router.GET("/"+path, func(c *gin.Context) {
				c.FileFromFS("build/"+path, http.FS(*embedFS))
			})
			continue
		}
		// add static folders
		staticFS, err := fs.Sub(embedFS, "build/"+path)
		if err != nil {
			return errs.Wrap(err)
		}
		switch path {
		case ".well-known":
			fallthrough
		case "_app":
			a.router.StaticFS(path, http.FS(staticFS))
		}
	}
	// fall back to the root index.html
	a.router.NoRoute(a.serveIndex)

	return nil
}

// serveIndex serves the single page app shell. When the csp meta was promoted
// to a header at startup it serves the stripped html with the full policy header,
// which replaces the strict header the security middleware set. Otherwise it
// serves the original template and the meta carries the resource directives.
func (a *administrationServer) serveIndex(c *gin.Context) {
	if a.spaIndexHTML != nil {
		c.Header("Content-Security-Policy", a.spaCSP)
		c.Data(http.StatusOK, "text/html; charset=utf-8", a.spaIndexHTML)
		return
	}
	c.HTML(http.StatusOK, "build/index.html", nil)
}

func (a *administrationServer) StartServer(
	conf *config.Config,
) (chan server.StartupMessage, net.Listener, error) {
	startupMessage := server.NewStartupMessageChannel()
	ln, err := net.Listen("tcp", conf.AdminNetAddress())
	if err != nil {
		return nil, nil, fmt.Errorf("failed to listen on %s due to: %s", conf.AdminNetAddress(), err)
	}
	err = a.LoadFrontend(ln)
	if err != nil {
		return nil, nil, errs.Wrap(err)
	}
	err = a.handleTLSCertificate(conf)
	if err != nil {
		return nil, nil, errs.Wrap(err)
	}

	a.Server = &http.Server{
		Handler: a.router,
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
	}
	a.Server.ErrorLog = log.New(
		&SkipFirstTlsToZapWriter{
			logger:    a.logger,
			serverPtr: a.Server,
		}, "", 0,
	)

	a.logger.Debugw("TLS settings",
		"certPath", conf.TLSCertPath(),
		"certKeyPath", conf.TLSKeyPath(),
	)

	// start the administration server
	adminHost := "admin.test"
	err = a.certMagicConfig.ManageSync(context.Background(), []string{adminHost})
	if err != nil {
		a.logger.Errorw("certmagic managesync failed", "error", err)
		return nil, nil, errs.Wrap(err)
	}
	go func() {
		if !conf.TLSAuto() {
			a.logger.Debugw("starting administration",
				"address", ln.Addr().String(),
			)
			err := a.Server.ServeTLS(
				ln,
				conf.TLSCertPath(),
				conf.TLSKeyPath(),
			)
			if err != nil && err != http.ErrServerClosed {
				log.Fatalf("failed to start administration server due to: %s", err)
			}
		} else {
			// Setup TLS config from CertMagic
			tlsConfig := a.certMagicConfig.TLSConfig()
			tlsConfig.NextProtos = append([]string{"h2", "http/1.1"}, tlsConfig.NextProtos...)

			// Create new TLS listener with the config
			tlsLn := tls.NewListener(ln, tlsConfig)
			a.logger.Debugw("starting administration with automatic TLS",
				"address", ln.Addr().String(),
				"domain", adminHost,
			)
			err := a.Server.Serve(tlsLn)
			if err != nil && err != http.ErrServerClosed {
				log.Fatalf("failed to start administration server due to: %s", err)
			}
		}
	}()

	// test the connection to the administration server
	// and send a startup message
	// TODO the connectivity check has been disabled as it fucks up the auto tls
	// as it calls the certmagic DecisionFunc from addreses such as ::1 and I am not
	// sure we it is safe to allow list all of them or if I know all of the potential addresses.
	/*
		go func() {
			a.logger.Debug("testing connectivity to administration server...")
			// wait for connection to the server
			attempts := 1
			for {
				dialer := &net.Dialer{
					Timeout:   time.Second,
					KeepAlive: time.Second,
				}
				conn, err := tls.DialWithDialer(
					dialer,
					"tcp",
					ln.Addr().String(),
					&tls.Config{
						InsecureSkipVerify: true,
					},
				)
				if err != nil {
					a.logger.Debugw("failed to connect to administration server",
						"attempt", attempts,
					)
					time.Sleep(1 * time.Second)
					if attempts == 3 {
						startupMessage <- server.NewStartupMessage(
							false,
							fmt.Errorf("failed to connect to administration server"),
						)
						break
					}
					attempts += 1
					continue
				}
				conn.Close()
				startupMessage <- server.NewStartupMessage(true, nil)
				break
			}
		}()
	*/
	startupMessage <- server.NewStartupMessage(true, nil)

	return startupMessage, ln, nil
}

// https://stackoverflow.com/questions/52294334/net-http-set-custom-logger
type fwdToZapWriter struct {
	logger *zap.SugaredLogger
}

func (fw *fwdToZapWriter) Write(p []byte) (n int, err error) {
	fw.logger.Errorw(string(p))
	return len(p), nil
}

// SkipFirstTlsToZapWriter is a weird Writer that replaces itself
// when it has seen a TLS handshake error it is used for handling
// a special annoying case where a health check on startup creates
// a tls handshake that we want to ignore
type SkipFirstTlsToZapWriter struct {
	logger *zap.SugaredLogger
	// ignore first tls
	serverPtr *http.Server
}

func (fw *SkipFirstTlsToZapWriter) Write(p []byte) (n int, err error) {
	if strings.Contains(string(p), "TLS handshake error") {
		// After catching the first TLS error, replace the ErrorLog with direct logger
		fw.serverPtr.ErrorLog = log.New(
			&fwdToZapWriter{
				logger: fw.logger,
			},
			"",
			0,
		)
		return len(p), nil
	}
	fw.logger.Errorw(string(p))
	return len(p), nil
}
