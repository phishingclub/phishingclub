package app

import (
	"net/http"
	"time"

	"github.com/caddyserver/certmagic"
	"github.com/phishingclub/phishingclub/ipdata"
	"github.com/phishingclub/phishingclub/password"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/script"
	"github.com/phishingclub/phishingclub/service"
	"github.com/phishingclub/phishingclub/utils"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// Services is a collection of services
type Services struct {
	Asset               *service.Asset
	Attachment          *service.Attachment
	File                *service.File
	Company             *service.Company
	InstallSetup        *service.InstallSetup
	Option              *service.Option
	Page                *service.Page
	Proxy               *service.Proxy
	Session             *service.Session
	User                *service.User
	Domain              *service.Domain
	Recipient           *service.Recipient
	RecipientGroup      *service.RecipientGroup
	SMTPConfiguration   *service.SMTPConfiguration
	Email               *service.Email
	CampaignTemplate    *service.CampaignTemplate
	Campaign            *service.Campaign
	Program             *service.Program
	AllowListing        *service.AllowListing
	Template            *service.Template
	APISender           *service.APISender
	AllowDeny           *service.AllowDeny
	Webhook             *service.Webhook
	ResourceTag         *service.ResourceTag
	Identifier          *service.Identifier
	Version             *service.Version
	SSO                 *service.SSO
	Update              *service.Update
	IPData              *service.IPData
	Import              *service.Import
	ContentRegistry     *service.ContentRegistry
	Backup              *service.Backup
	IPAllowList         *service.IPAllowListService
	ProxySessionManager *service.ProxySessionManager
	OAuthProvider       *service.OAuthProvider
	MicrosoftDeviceCode *service.MicrosoftDeviceCode
	CompanyScimConfig   *service.CompanyScimConfig
	CompanyReportConfig *service.CompanyReportConfig
	CampaignDefaults    *service.CampaignDefaults
	// PortalHooks connects the admin services to the company portal
	PortalHooks  *service.PortalHooks
	PortalPolicy *service.PortalPolicy
	CompanyAdmin *service.CompanyAdmin
	// PortalAuth is the portal login and the store of portal sessions
	PortalAuth *service.PortalAuth
	// PortalSSO is the per company SSO of the portal
	PortalSSO *service.PortalSSO
	// Portal is the read API of the portal
	Portal         *service.Portal
	ReportInbox    *service.ReportInbox
	Scim           *service.Scim
	RemoteBrowser  *service.RemoteBrowser
	ReportTemplate *service.ReportTemplate
	Branding       *service.Branding
	Script         *service.Script
	// ScriptDispatcher is the worker pool for event triggered scripts, exposed so
	// graceful shutdown can drain in flight jobs. Nil when the feature is disabled.
	ScriptDispatcher *script.Dispatcher
}

// NewServices creates a collection of services
func NewServices(
	db *gorm.DB,
	repositories *Repositories,
	logger *zap.SugaredLogger,
	auditLogger *zap.SugaredLogger,
	utilities *Utilities,
	assetPath string,
	attachmentPath string,
	ownManagedCertificatePath string,
	enviroment string,
	certMagicConfig *certmagic.Config,
	certMagicCache *certmagic.Cache,
	filePath string,
	ipTrust utils.IPTrust,
	remoteBrowserExecPath string,
	brandingPath string,
	scriptEnabled bool,
) *Services {
	common := service.Common{
		Logger:      logger,
		AuditLogger: auditLogger,
	}
	// the script dispatcher only exists when the feature is enabled at the
	// server level. When nil the campaign service skips script dispatch.
	var scriptDispatcher *script.Dispatcher
	if scriptEnabled {
		scriptDispatcher = script.NewDispatcher(
			logger,
			script.DefaultWorkers,
			script.DefaultQueueSize,
			script.DefaultTimeout,
		)
		scriptDispatcher.Start()
	}
	microsoftDeviceCodeService := &service.MicrosoftDeviceCode{
		Common:                        common,
		MicrosoftDeviceCodeRepository: repositories.MicrosoftDeviceCode,
		CampaignRepository:            repositories.Campaign,
		CampaignRecipientRepository:   repositories.CampaignRecipient,
		RecipientRepository:           repositories.Recipient,
		HTTPClient:                    &http.Client{Timeout: 15 * time.Second},
	}
	templateService := &service.Template{
		Common:                     common,
		RecipientRepository:        repositories.Recipient,
		OptionRepository:           repositories.Option,
		RemoteBrowserRepository:    repositories.RemoteBrowser,
		MicrosoftDeviceCodeService: microsoftDeviceCodeService,
	}
	file := &service.File{
		Common: common,
	}
	asset := &service.Asset{
		Common:              common,
		RootFolder:          assetPath,
		FileService:         file,
		AssetRepository:     repositories.Asset,
		DomainRepository:    repositories.Domain,
		CompanyRepository:   repositories.Company,
		AllowDenyRepository: repositories.AllowDeny,
	}
	attachment := &service.Attachment{
		Common:               common,
		RootFolder:           attachmentPath,
		FileService:          file,
		AttachmentRepository: repositories.Attachment,
		EmailRepository:      repositories.Email,
		CompanyRepository:    repositories.Company,
	}
	installSetup := &service.InstallSetup{
		Common:            common,
		UserRepository:    repositories.User,
		RoleRepository:    repositories.Role,
		CompanyRepository: repositories.Company,
		PasswordHasher:    utilities.PasswordHasher,
	}
	sessionService := &service.Session{
		Common:            common,
		SessionRepository: repositories.Session,
		UserRepository:    repositories.User,
	}
	optionService := &service.Option{
		Common:           common,
		OptionRepository: repositories.Option,
		DomainRepository: repositories.Domain,
	}
	passkeyService := &service.Passkey{
		Common:     common,
		Repository: repositories.Passkey,
	}
	userService := &service.User{
		Common:            common,
		PasskeyService:    passkeyService,
		UserRepository:    repositories.User,
		RoleRepository:    repositories.Role,
		CompanyRepository: repositories.Company,
		PasswordHasher:    utilities.PasswordHasher,
		PasswordVerifier:  password.NewArgon2Verifier(),
		TOTPReplayCache:   service.NewTOTPReplayCache(),
		SessionRepository: repositories.Session,
	}
	recipient := &service.Recipient{
		Common:                      common,
		RecipientRepository:         repositories.Recipient,
		RecipientGroupRepository:    repositories.RecipientGroup,
		CampaignRepository:          repositories.Campaign,
		CampaignRecipientRepository: repositories.CampaignRecipient,
		ProgramRepository:           repositories.Program,
		CompanyRepository:           repositories.Company,
		// a deleted person's device codes and captured tokens are removed
		MicrosoftDeviceCodeRepository: repositories.MicrosoftDeviceCode,
	}

	recipientGroup := &service.RecipientGroup{
		Common:                      common,
		CampaignRepository:          repositories.Campaign,
		CampaignRecipientRepository: repositories.CampaignRecipient,
		RecipientGroupRepository:    repositories.RecipientGroup,
		RecipientRepository:         repositories.Recipient,
		RecipientService:            recipient,
		ProgramRepository:           repositories.Program,
		DB:                          db,
		CompanyRepository:           repositories.Company,
	}
	webhook := &service.Webhook{
		Common:             common,
		CampaignRepository: repositories.Campaign,
		WebhookRepository:  repositories.Webhook,
		ProgramRepository:  repositories.Program,
		CompanyRepository:  repositories.Company,
	}
	// a standalone runner powers the editor test panel (capture mode)
	var scriptTestRunner *script.Runner
	if scriptEnabled {
		scriptTestRunner = &script.Runner{
			Logger:     logger,
			HTTPClient: &http.Client{Timeout: 30 * time.Second},
			Timeout:    30 * time.Second,
		}
	}
	scriptSvc := &service.Script{
		Common:             common,
		CampaignRepository: repositories.Campaign,
		ScriptRepository:   repositories.Script,
		TestRunner:         scriptTestRunner,
		CompanyRepository:  repositories.Company,
	}

	campaignTemplate := &service.CampaignTemplate{
		Common:                     common,
		CampaignTemplateRepository: repositories.CampaignTemplate,
		CampaignRepository:         repositories.Campaign,
		IdentifierRepository:       repositories.Identifier,
		ProgramRepository:          repositories.Program,
		CompanyRepository:          repositories.Company,
		TemplateService:            templateService,
	}
	apiSender := &service.APISender{
		Common:                  common,
		APISenderRepository:     repositories.APISender,
		TemplateService:         templateService,
		CampaignTemplateService: campaignTemplate,
		CompanyRepository:       repositories.Company,
	}
	smtpConfiguration := &service.SMTPConfiguration{
		Common:                      common,
		SMTPConfigurationRepository: repositories.SMTPConfiguration,
		CampaignTemplateService:     campaignTemplate,
		CompanyRepository:           repositories.Company,
	}
	page := &service.Page{
		Common:                  common,
		CampaignRepository:      repositories.Campaign,
		PageRepository:          repositories.Page,
		CampaignTemplateService: campaignTemplate,
		TemplateService:         templateService,
		DomainRepository:        repositories.Domain,
		ProgramRepository:       repositories.Program,
		CompanyRepository:       repositories.Company,
	}
	portalHooks := service.NewPortalHooks()
	domain := &service.Domain{
		PortalPolicyRepository:    repositories.PortalPolicy,
		PortalHooks:               portalHooks,
		Common:                    common,
		OwnManagedCertificatePath: ownManagedCertificatePath,
		CertMagicConfig:           certMagicConfig,
		CertMagicCache:            certMagicCache,
		DomainRepository:          repositories.Domain,
		CompanyRepository:         repositories.Company,
		OptionRepository:          repositories.Option,
		CampaignTemplateService:   campaignTemplate,
		AssetService:              asset,
		FileService:               file,
		TemplateService:           templateService,
	}
	proxySessionManager := service.NewProxySessionManager(common)
	// a recipient delete ends the proxy sessions of the person
	recipient.ProxySessionManager = proxySessionManager
	proxy := &service.Proxy{
		Common:                  common,
		ProxyRepository:         repositories.Proxy,
		DomainRepository:        repositories.Domain,
		CampaignRepository:      repositories.Campaign,
		CampaignTemplateService: campaignTemplate,
		DomainService:           domain,
		ProxySessionManager:     proxySessionManager,
		ScriptEnabled:           scriptEnabled,
		CompanyRepository:       repositories.Company,
	}
	ipAllowListService := service.NewIPAllowListService(common, repositories.Proxy)
	email := &service.Email{
		Common:                  common,
		AttachmentPath:          attachmentPath,
		AttachmentService:       attachment,
		DomainService:           domain,
		EmailRepository:         repositories.Email,
		SMTPService:             smtpConfiguration,
		RecipientService:        recipient,
		TemplateService:         templateService,
		CampaignTemplateService: campaignTemplate,
		CompanyRepository:       repositories.Company,
	}
	remoteBrowser := &service.RemoteBrowser{
		Common:                  common,
		RemoteBrowserRepository: repositories.RemoteBrowser,
		CompanyRepository:       repositories.Company,
	}
	lureCode := &service.LureCode{
		CampaignRecipientRepository: repositories.CampaignRecipient,
		Logger:                      common.Logger,
	}
	campaign := &service.Campaign{
		Common:                        common,
		LureCodeService:               lureCode,
		CampaignRepository:            repositories.Campaign,
		CampaignRecipientRepository:   repositories.CampaignRecipient,
		RecipientRepository:           repositories.Recipient,
		RecipientGroupRepository:      repositories.RecipientGroup,
		AllowDenyRepository:           repositories.AllowDeny,
		WebhookRepository:             repositories.Webhook,
		ScriptRepository:              repositories.Script,
		ScriptDispatcher:              scriptDispatcher,
		CampaignTemplateService:       campaignTemplate,
		DomainService:                 domain,
		RecipientService:              recipient,
		MailService:                   email,
		APISenderService:              apiSender,
		SMTPConfigService:             smtpConfiguration,
		WebhookService:                webhook,
		TemplateService:               templateService,
		MicrosoftDeviceCodeRepository: repositories.MicrosoftDeviceCode,
		AttachmentPath:                attachmentPath,
		RemoteBrowserService:          remoteBrowser,
		ProxySessionManager:           proxySessionManager,
		ReportTemplateRepository:      repositories.ReportTemplate,
		CompanyReportConfigRepository: repositories.CompanyReportConfig,
		ReportSendLogRepository:       repositories.ReportSendLog,
		ReportInboxRepository:         repositories.ReportInbox,
		OptionService:                 optionService,
		RemoteBrowserExecPath:         remoteBrowserExecPath,
		IPTrust:                       ipTrust,
		CompanyRepository:             repositories.Company,
	}
	// wire campaign service into microsoft device code service now that campaign is constructed
	microsoftDeviceCodeService.CampaignService = campaign
	program := &service.Program{
		Common:                      common,
		ProgramRepository:           repositories.Program,
		CampaignRepository:          repositories.Campaign,
		CampaignRecipientRepository: repositories.CampaignRecipient,
		RecipientRepository:         repositories.Recipient,
		RecipientGroupRepository:    repositories.RecipientGroup,
		CampaignTemplateService:     campaignTemplate,
		CampaignService:             campaign,
		AllowDenyRepository:         repositories.AllowDeny,
		WebhookRepository:           repositories.Webhook,
		PageRepository:              repositories.Page,
		CompanyRepository:           repositories.Company,
		// the program report and the automated report email
		ReportTemplateRepository:      repositories.ReportTemplate,
		CompanyReportConfigRepository: repositories.CompanyReportConfig,
		ReportSendLogRepository:       repositories.ReportSendLog,
		SMTPConfigService:             smtpConfiguration,
		OptionService:                 optionService,
		RemoteBrowserExecPath:         remoteBrowserExecPath,
	}
	recipient.ProgramService = program
	campaignTemplate.ProgramService = program
	// the sender holds and plans again the sends of a program's hidden campaigns
	campaign.ProgramService = program
	allowListing := &service.AllowListing{
		Common:                     common,
		CampaignTemplateRepository: repositories.CampaignTemplate,
		CampaignRepository:         repositories.Campaign,
		ProgramRepository:          repositories.Program,
		DomainRepository:           repositories.Domain,
	}
	allowDeny := &service.AllowDeny{
		Common:              common,
		AllowDenyRepository: repositories.AllowDeny,
		CampaignRepository:  repositories.Campaign,
		ProgramRepository:   repositories.Program,
		AssetRepository:     repositories.Asset,
		CompanyRepository:   repositories.Company,
	}
	resourceTag := &service.ResourceTag{
		Common:                common,
		ResourceTagRepository: repositories.ResourceTag,
	}
	identifier := &service.Identifier{
		Common:               common,
		IdentifierRepository: repositories.Identifier,
	}
	companyService := &service.Company{
		Common:                        common,
		DomainService:                 domain,
		PageService:                   page,
		EmailService:                  email,
		SMTPConfigurationService:      smtpConfiguration,
		APISenderService:              apiSender,
		RecipientService:              recipient,
		RecipientGroupService:         recipientGroup,
		CampaignService:               campaign,
		CampaignTemplate:              campaignTemplate,
		ProgramService:                program,
		AllowDenyService:              allowDeny,
		WebhookService:                webhook,
		ScriptService:                 scriptSvc,
		AssetService:                  asset,
		CompanyRepository:             repositories.Company,
		ReportInboxRepository:         repositories.ReportInbox,
		CompanyReportConfigRepository: repositories.CompanyReportConfig,
		CampaignDefaultsRepository:    repositories.CampaignDefaults,
		PortalPolicyRepository:        repositories.PortalPolicy,
		PortalSessionRepository:       repositories.PortalSession,
		PortalSSORepository:           repositories.PortalSSO,
		UserRepository:                repositories.User,
		PortalHooks:                   portalHooks,
		ReportSendLogRepository:       repositories.ReportSendLog,
		CompanyScimConfigRepository:   repositories.CompanyScimConfig,
		AttachmentService:             attachment,
	}
	versionService := &service.Version{Common: common}
	ssoService := &service.SSO{
		Common:         common,
		OptionsService: optionService,
		UserService:    userService,
		SessionService: sessionService,
		// MSALClient:     msalClient, this dependency is set AFTER this function
	}
	backupService := &service.Backup{
		Common:        common,
		OptionService: optionService,
		DB:            db,
		FilePath:      filePath,
	}
	updateService := &service.Update{
		Common:        common,
		OptionService: optionService,
	}
	ipDataService := &service.IPData{
		Common: common,
		Store:  ipdata.Get(),
	}
	importService := &service.Import{
		Common:          common,
		Asset:           asset,
		Page:            page,
		Email:           email,
		File:            file,
		EmailRepository: repositories.Email,
		PageRepository:  repositories.Page,
	}
	oauthProvider := &service.OAuthProvider{
		Common:                  common,
		OAuthProviderRepository: repositories.OAuthProvider,
		OAuthStateRepository:    repositories.OAuthState,
		ReportInboxRepository:   repositories.ReportInbox,
		CompanyRepository:       repositories.Company,
	}

	// inject oauth provider service into api sender
	apiSender.OAuthProviderService = oauthProvider
	companyScimConfig := &service.CompanyScimConfig{
		Common:                      common,
		CompanyScimConfigRepository: repositories.CompanyScimConfig,
		CompanyRepository:           repositories.Company,
	}
	scim := &service.Scim{
		Common:                      common,
		CompanyScimConfigRepository: repositories.CompanyScimConfig,
		CompanyScimConfigService:    companyScimConfig,
		RecipientRepository:         repositories.Recipient,
		RecipientGroupRepository:    repositories.RecipientGroup,
		RecipientService:            recipient,
		OptionService:               optionService,
		CampaignRepository:          repositories.Campaign,
		CampaignRecipientRepository: repositories.CampaignRecipient,
		ProgramRepository:           repositories.Program,
		CompanyRepository:           repositories.Company,
		RecipientGroupService:       recipientGroup,
	}

	reportTemplate := &service.ReportTemplate{
		Common:                   common,
		ReportTemplateRepository: repositories.ReportTemplate,
		RemoteBrowserExecPath:    remoteBrowserExecPath,
		DomainService:            domain,
		CompanyRepository:        repositories.Company,
	}

	contentRegistry := &service.ContentRegistry{
		Common:                      common,
		RegistryRepository:          repositories.Registry,
		Page:                        page,
		Email:                       email,
		Asset:                       asset,
		File:                        file,
		Domain:                      domain,
		Proxy:                       proxy,
		Script:                      scriptSvc,
		AllowDeny:                   allowDeny,
		RemoteBrowser:               remoteBrowser,
		ReportTemplate:              reportTemplate,
		SMTPConfiguration:           smtpConfiguration,
		APISender:                   apiSender,
		OAuthProvider:               oauthProvider,
		Webhook:                     webhook,
		Attachment:                  attachment,
		CampaignTemplate:            campaignTemplate,
		PageRepository:              repositories.Page,
		EmailRepository:             repositories.Email,
		DomainRepository:            repositories.Domain,
		ProxyRepository:             repositories.Proxy,
		SMTPConfigurationRepository: repositories.SMTPConfiguration,
		APISenderRepository:         repositories.APISender,
		ReportInboxRepository:       repositories.ReportInbox,
		OAuthProviderRepository:     repositories.OAuthProvider,
		CampaignTemplateRepository:  repositories.CampaignTemplate,
		IdentifierRepository:        repositories.Identifier,
	}

	companyReportConfig := &service.CompanyReportConfig{
		Common:                        common,
		CompanyReportConfigRepository: repositories.CompanyReportConfig,
		ReportSendLogRepository:       repositories.ReportSendLog,
		CompanyRepository:             repositories.Company,
		RecipientGroupRepository:      repositories.RecipientGroup,
	}

	campaignDefaults := &service.CampaignDefaults{
		Common:                     common,
		CampaignDefaultsRepository: repositories.CampaignDefaults,
		CompanyRepository:          repositories.Company,
	}

	portalPolicy := &service.PortalPolicy{
		Common:                 common,
		PortalPolicyRepository: repositories.PortalPolicy,
		CompanyRepository:      repositories.Company,
		DomainRepository:       repositories.Domain,
		DomainService:          domain,
		SSORepository:          repositories.PortalSSO,
		PortalHooks:            portalHooks,
		AllowDenyRepository:    repositories.AllowDeny,
	}
	allowDeny.PortalPolicyService = portalPolicy
	companyAdmin := &service.CompanyAdmin{
		Common:            common,
		PasskeyService:    passkeyService,
		UserRepository:    repositories.User,
		RoleRepository:    repositories.Role,
		CompanyRepository: repositories.Company,
		PasswordHasher:    utilities.PasswordHasher,
		PortalHooks:       portalHooks,
	}
	portalAuth := &service.PortalAuth{
		Common:                 common,
		SessionRepository:      repositories.PortalSession,
		UserRepository:         repositories.User,
		CompanyRepository:      repositories.Company,
		DomainRepository:       repositories.Domain,
		PortalPolicyRepository: repositories.PortalPolicy,
		PolicyService:          portalPolicy,
		UserService:            userService,
		PasswordVerifier:       password.NewArgon2VerifierWithPool(password.PortalPool),
		PasswordHasher:         utilities.PasswordHasher.WithPool(password.PortalPool),
		SSORepository:          repositories.PortalSSO,
		ProgramService:         program,
		PasskeyService:         passkeyService,
	}
	portalHooks.SetSessionStore(portalAuth)
	portalSSO := &service.PortalSSO{
		Common:            common,
		SSORepository:     repositories.PortalSSO,
		UserRepository:    repositories.User,
		CompanyRepository: repositories.Company,
		DomainRepository:  repositories.Domain,
		SessionRepository: repositories.PortalSession,
		PolicyService:     portalPolicy,
		Auth:              portalAuth,
	}
	portalHooks.OnChange(portalSSO.OnPortalChange)

	reportInbox := &service.ReportInbox{
		Common:                      common,
		ReportInboxRepository:       repositories.ReportInbox,
		CompanyRepository:           repositories.Company,
		CampaignRecipientRepository: repositories.CampaignRecipient,
		CampaignService:             campaign,
		OAuthProviderService:        oauthProvider,
	}
	companyService.CancelReportInboxPoll = reportInbox.CancelPoll

	brandingService := &service.Branding{
		Common:                   common,
		RootFolder:               brandingPath,
		OptionRepository:         repositories.Option,
		FileService:              file,
		PortalBrandingRepository: repositories.PortalBranding,
		CompanyRepository:        repositories.Company,
	}
	companyService.BrandingService = brandingService

	return &Services{
		ContentRegistry:     contentRegistry,
		ResourceTag:         resourceTag,
		CompanyScimConfig:   companyScimConfig,
		CompanyReportConfig: companyReportConfig,
		CampaignDefaults:    campaignDefaults,
		PortalHooks:         portalHooks,
		PortalPolicy:        portalPolicy,
		CompanyAdmin:        companyAdmin,
		PortalAuth:          portalAuth,
		PortalSSO:           portalSSO,
		Portal: &service.Portal{
			Common:                     common,
			PortalRepository:           &repository.Portal{DB: db},
			CampaignRepository:         repositories.Campaign,
			RecipientGroupRepository:   repositories.RecipientGroup,
			CampaignService:            campaign,
			ProgramService:             program,
			CampaignTemplateRepository: repositories.CampaignTemplate,
			EmailRepository:            repositories.Email,
			DomainRepository:           repositories.Domain,
			TemplateService:            templateService,
			PageRepository:             repositories.Page,
			MailService:                email,
			AllowListingService:        allowListing,
		},
		ReportInbox:         reportInbox,
		Scim:                scim,
		Asset:               asset,
		Attachment:          attachment,
		Company:             companyService,
		File:                file,
		InstallSetup:        installSetup,
		Option:              optionService,
		Page:                page,
		Proxy:               proxy,
		Session:             sessionService,
		User:                userService,
		Domain:              domain,
		Recipient:           recipient,
		RecipientGroup:      recipientGroup,
		SMTPConfiguration:   smtpConfiguration,
		Email:               email,
		Template:            templateService,
		CampaignTemplate:    campaignTemplate,
		Campaign:            campaign,
		Program:             program,
		AllowListing:        allowListing,
		APISender:           apiSender,
		AllowDeny:           allowDeny,
		Webhook:             webhook,
		Identifier:          identifier,
		Version:             versionService,
		SSO:                 ssoService,
		Update:              updateService,
		IPData:              ipDataService,
		Import:              importService,
		Backup:              backupService,
		IPAllowList:         ipAllowListService,
		ProxySessionManager: proxySessionManager,
		OAuthProvider:       oauthProvider,
		MicrosoftDeviceCode: microsoftDeviceCodeService,
		RemoteBrowser:       remoteBrowser,
		ReportTemplate:      reportTemplate,
		Branding:            brandingService,
		Script:              scriptSvc,
		ScriptDispatcher:    scriptDispatcher,
	}
}
