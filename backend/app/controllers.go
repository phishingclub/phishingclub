package app

import (
	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/controller"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// Controllers is a collection of controllers
type Controllers struct {
	Asset               *controller.Asset
	Attachment          *controller.Attachment
	Company             *controller.Company
	Health              *controller.Health
	Installer           *controller.Install
	InitialSetup        *controller.InitialSetup
	Page                *controller.Page
	Proxy               *controller.Proxy
	Log                 *controller.Log
	Option              *controller.Option
	User                *controller.User
	Domain              *controller.Domain
	Recipient           *controller.Recipient
	RecipientGroup      *controller.RecipientGroup
	SMTPConfiguration   *controller.SMTPConfiguration
	Email               *controller.Email
	CampaignTemplate    *controller.CampaignTemplate
	Campaign            *controller.Campaign
	Program             *controller.Program
	AllowListing        *controller.AllowListing
	QR                  *controller.QRGenerator
	Preview             *controller.Preview
	APISender           *controller.APISender
	AllowDeny           *controller.AllowDeny
	GeoIP               *controller.GeoIP
	IPData              *controller.IPData
	Webhook             *controller.Webhook
	ResourceTag         *controller.ResourceTag
	Identifier          *controller.Identifier
	Version             *controller.Version
	SSO                 *controller.SSO
	Update              *controller.Update
	Import              *controller.Import
	ContentRegistry     *controller.ContentRegistry
	Backup              *controller.Backup
	IPAllowList         *controller.IPAllowList
	OAuthProvider       *controller.OAuthProvider
	CompanyScimConfig   *controller.CompanyScimConfig
	CompanyReportConfig *controller.CompanyReportConfig
	CampaignDefaults    *controller.CampaignDefaults
	CompanyPortal       *controller.CompanyPortal
	ReportInbox         *controller.ReportInbox
	Scim                *controller.Scim
	RemoteBrowser       *controller.RemoteBrowserController
	ReportTemplate      *controller.ReportTemplate
	Branding            *controller.Branding
	Script              *controller.Script
}

// NewControllers creates a collection of controllers
func NewControllers(
	staticAssetPath string,
	attachmentsPath string,
	repositories *Repositories,
	services *Services,
	logger *zap.SugaredLogger,
	atomLogger *zap.AtomicLevel,
	utillities *Utilities,
	db *gorm.DB,
	conf *config.Config,
) *Controllers {
	common := controller.Common{
		SessionService: services.Session,
		Logger:         logger,
		Response:       utillities.JSONResponseHandler,
	}
	asset := &controller.Asset{
		Common:          common,
		StaticAssetPath: staticAssetPath,
		AssetService:    services.Asset,
		OptionService:   services.Option,
		DomainService:   services.Domain,
	}
	attachment := &controller.Attachment{
		Common:               common,
		StaticAttachmentPath: attachmentsPath,
		AttachmentService:    services.Attachment,
		OptionService:        services.Option,
		TemplateService:      services.Template,
		CompanyService:       services.Company,
	}
	company := &controller.Company{
		Common:           common,
		CampaignService:  services.Campaign,
		CompanyService:   services.Company,
		RecipientService: services.Recipient,
	}
	initialSetup := &controller.InitialSetup{
		Common:           common,
		CLIOutputter:     utillities.CLIOutputter,
		OptionRepository: repositories.Option,
		InstallService:   services.InstallSetup,
		OptionService:    services.Option,
	}
	installer := &controller.Install{
		Common:            common,
		UserRepository:    repositories.User,
		CompanyRepository: repositories.Company,
		OptionRepository:  repositories.Option,
		PasswordHasher:    *utillities.PasswordHasher,
		DB:                db,
		ImportService:     services.Import,
		InstallService:    services.InstallSetup,
	}
	health := &controller.Health{}
	log := &controller.Log{
		Common:        common,
		OptionService: services.Option,
		Database:      db,
		LoggerAtom:    atomLogger,
	}
	page := &controller.Page{
		Common:          common,
		PageService:     services.Page,
		TemplateService: services.Template,
	}
	contentRegistry := &controller.ContentRegistry{
		Common:                 common,
		ContentRegistryService: services.ContentRegistry,
	}
	proxy := &controller.Proxy{
		Common:       common,
		ProxyService: services.Proxy,
	}
	option := &controller.Option{
		Common:        common,
		OptionService: services.Option,
	}
	user := &controller.User{
		Common:      common,
		UserService: services.User,
		SSOService:  services.SSO,
		Config:      conf,
	}
	domain := &controller.Domain{
		Common:        common,
		DomainService: services.Domain,
	}
	recipient := &controller.Recipient{
		Common:           common,
		RecipientService: services.Recipient,
	}
	recipientGroup := &controller.RecipientGroup{
		Common:                common,
		RecipientGroupService: services.RecipientGroup,
	}
	smtpConfiguration := &controller.SMTPConfiguration{
		Common:                   common,
		SMTPConfigurationService: services.SMTPConfiguration,
	}
	email := &controller.Email{
		Common:          common,
		EmailService:    services.Email,
		TemplateService: services.Template,
		EmailRepository: repositories.Email,
	}
	campaignTemplate := &controller.CampaignTemplate{
		Common:                  common,
		CampaignTemplateService: services.CampaignTemplate,
	}
	campaign := &controller.Campaign{
		Common:          common,
		CampaignService: services.Campaign,
	}
	allowListing := &controller.AllowListing{
		Common:              common,
		AllowListingService: services.AllowListing,
	}
	program := &controller.Program{
		Common:         common,
		ProgramService: services.Program,
	}
	qr := &controller.QRGenerator{
		Common: common,
	}
	preview := &controller.Preview{
		Common: common,
	}
	apiSender := &controller.APISender{
		Common:           common,
		APISenderService: services.APISender,
	}
	allowDeny := &controller.AllowDeny{
		Common:           common,
		AllowDenyService: services.AllowDeny,
	}
	webhook := &controller.Webhook{
		Common:         common,
		WebhookService: services.Webhook,
	}
	script := &controller.Script{
		Common:        common,
		ScriptService: services.Script,
		Enabled:       conf.Script.Enabled,
	}
	resourceTag := &controller.ResourceTag{
		Common:             common,
		ResourceTagService: services.ResourceTag,
	}
	identifier := &controller.Identifier{
		Common:            common,
		IdentifierService: services.Identifier,
	}
	version := &controller.Version{Common: common}
	sso := &controller.SSO{Common: common, SSO: services.SSO, Config: conf}
	update := &controller.Update{
		Common:        common,
		UpdateService: services.Update,
		OptionService: services.Option,
		BackupService: services.Backup,
	}
	importController := &controller.Import{
		Common:        common,
		ImportService: services.Import,
	}
	backup := &controller.Backup{
		Common:        common,
		BackupService: services.Backup,
	}
	ipAllowList := &controller.IPAllowList{
		Common:             common,
		IPAllowListService: services.IPAllowList,
	}
	geoIP := &controller.GeoIP{
		Common: common,
	}
	ipData := &controller.IPData{
		Common:        common,
		IPDataService: services.IPData,
	}
	oauthProvider := &controller.OAuthProvider{
		Common:               common,
		OAuthProviderService: services.OAuthProvider,
		Config:               conf,
	}
	companyScimConfig := &controller.CompanyScimConfig{
		Common:                   common,
		CompanyScimConfigService: services.CompanyScimConfig,
		ScimService:              services.Scim,
	}
	companyReportConfig := &controller.CompanyReportConfig{
		Common:                     common,
		CompanyReportConfigService: services.CompanyReportConfig,
		CampaignService:            services.Campaign,
	}
	campaignDefaults := &controller.CampaignDefaults{
		Common:                  common,
		CampaignDefaultsService: services.CampaignDefaults,
	}
	companyPortal := &controller.CompanyPortal{
		Common:              common,
		PortalPolicyService: services.PortalPolicy,
		CompanyAdminService: services.CompanyAdmin,
		PortalSSOService:    services.PortalSSO,
		BrandingService:     services.Branding,
	}
	reportInbox := &controller.ReportInbox{
		Common:             common,
		ReportInboxService: services.ReportInbox,
	}
	scim := &controller.Scim{
		Common:      common,
		ScimService: services.Scim,
		IPTrust:     conf.IPSecurity.ClientIPTrust(),
	}
	remoteBrowser := &controller.RemoteBrowserController{
		Common:                      common,
		RemoteBrowserService:        services.RemoteBrowser,
		RemoteBrowserRepository:     repositories.RemoteBrowser,
		CampaignRecipientRepository: repositories.CampaignRecipient,
		CampaignRepository:          repositories.Campaign,
		CampaignService:             services.Campaign,
		ScriptService:               services.Script,
		ExecPath:                    conf.RemoteBrowser.ExecPath,
		Enabled:                     conf.RemoteBrowser.Enabled,
		IPTrust:                     conf.IPSecurity.ClientIPTrust(),
	}
	reportTemplate := &controller.ReportTemplate{
		Common:                common,
		ReportTemplateService: services.ReportTemplate,
		CampaignService:       services.Campaign,
		OptionService:         services.Option,
	}
	branding := &controller.Branding{
		Common:          common,
		BrandingService: services.Branding,
	}

	return &Controllers{
		ContentRegistry:     contentRegistry,
		Asset:               asset,
		Attachment:          attachment,
		Company:             company,
		Installer:           installer,
		InitialSetup:        initialSetup,
		Health:              health,
		Page:                page,
		Proxy:               proxy,
		Log:                 log,
		Option:              option,
		User:                user,
		Domain:              domain,
		Recipient:           recipient,
		RecipientGroup:      recipientGroup,
		SMTPConfiguration:   smtpConfiguration,
		Email:               email,
		CampaignTemplate:    campaignTemplate,
		Campaign:            campaign,
		Program:             program,
		AllowListing:        allowListing,
		QR:                  qr,
		Preview:             preview,
		APISender:           apiSender,
		AllowDeny:           allowDeny,
		GeoIP:               geoIP,
		IPData:              ipData,
		Webhook:             webhook,
		ResourceTag:         resourceTag,
		Identifier:          identifier,
		Version:             version,
		SSO:                 sso,
		Update:              update,
		Import:              importController,
		Backup:              backup,
		IPAllowList:         ipAllowList,
		OAuthProvider:       oauthProvider,
		CompanyScimConfig:   companyScimConfig,
		CompanyReportConfig: companyReportConfig,
		CampaignDefaults:    campaignDefaults,
		CompanyPortal:       companyPortal,
		ReportInbox:         reportInbox,
		Scim:                scim,
		RemoteBrowser:       remoteBrowser,
		ReportTemplate:      reportTemplate,
		Branding:            branding,
		Script:              script,
	}
}
