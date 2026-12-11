package app

import (
	"github.com/phishingclub/phishingclub/repository"
	"gorm.io/gorm"
)

// Repositories is a collection of repositories
type Repositories struct {
	Asset               *repository.Asset
	Attachment          *repository.Attachment
	Company             *repository.Company
	Option              *repository.Option
	Page                *repository.Page
	Registry            *repository.Registry
	Proxy               *repository.Proxy
	Role                *repository.Role
	Session             *repository.Session
	User                *repository.User
	Domain              *repository.Domain
	Recipient           *repository.Recipient
	RecipientGroup      *repository.RecipientGroup
	SMTPConfiguration   *repository.SMTPConfiguration
	Email               *repository.Email
	Campaign            *repository.Campaign
	CampaignRecipient   *repository.CampaignRecipient
	CampaignTemplate    *repository.CampaignTemplate
	Program             *repository.Program
	APISender           *repository.APISender
	AllowDeny           *repository.AllowDeny
	Webhook             *repository.Webhook
	ResourceTag         *repository.ResourceTag
	Identifier          *repository.Identifier
	OAuthProvider       *repository.OAuthProvider
	OAuthState          *repository.OAuthState
	MicrosoftDeviceCode *repository.MicrosoftDeviceCode
	CompanyScimConfig   *repository.CompanyScimConfig
	CompanyReportConfig *repository.CompanyReportConfig
	CampaignDefaults    *repository.CampaignDefaults
	PortalPolicy        *repository.CompanyPortalPolicy
	PortalSession       *repository.PortalSession
	Passkey             *repository.Passkey
	PortalSSO           *repository.CompanyPortalSSO
	PortalBranding      *repository.PortalBranding
	ReportInbox         *repository.ReportInbox
	ReportSendLog       *repository.ReportSendLog
	RemoteBrowser       *repository.RemoteBrowser
	ReportTemplate      *repository.ReportTemplate
	Script              *repository.Script
}

// NewRepositories creates a collection of repositories
func NewRepositories(
	db *gorm.DB,
) *Repositories {
	option := &repository.Option{DB: db}
	return &Repositories{
		Asset:               &repository.Asset{DB: db},
		Attachment:          &repository.Attachment{DB: db},
		Company:             &repository.Company{DB: db},
		Option:              option,
		Page:                &repository.Page{DB: db},
		Registry:            &repository.Registry{DB: db},
		Proxy:               &repository.Proxy{DB: db},
		Role:                &repository.Role{DB: db},
		Session:             &repository.Session{DB: db},
		User:                &repository.User{DB: db},
		Domain:              &repository.Domain{DB: db},
		Recipient:           &repository.Recipient{DB: db, OptionRepository: option},
		RecipientGroup:      &repository.RecipientGroup{DB: db},
		SMTPConfiguration:   &repository.SMTPConfiguration{DB: db},
		Email:               &repository.Email{DB: db},
		Campaign:            &repository.Campaign{DB: db, EventLimiter: repository.NewEventLimiter()},
		CampaignRecipient:   &repository.CampaignRecipient{DB: db},
		CampaignTemplate:    &repository.CampaignTemplate{DB: db},
		Program:             &repository.Program{DB: db},
		APISender:           &repository.APISender{DB: db},
		AllowDeny:           &repository.AllowDeny{DB: db},
		Webhook:             &repository.Webhook{DB: db},
		ResourceTag:         &repository.ResourceTag{DB: db},
		Identifier:          &repository.Identifier{DB: db},
		OAuthProvider:       &repository.OAuthProvider{DB: db},
		OAuthState:          &repository.OAuthState{DB: db},
		MicrosoftDeviceCode: &repository.MicrosoftDeviceCode{DB: db},
		CompanyScimConfig:   &repository.CompanyScimConfig{DB: db},
		CompanyReportConfig: &repository.CompanyReportConfig{DB: db},
		CampaignDefaults:    &repository.CampaignDefaults{DB: db},
		PortalPolicy:        &repository.CompanyPortalPolicy{DB: db},
		PortalSession:       &repository.PortalSession{DB: db},
		Passkey:             &repository.Passkey{DB: db},
		PortalSSO:           &repository.CompanyPortalSSO{DB: db},
		PortalBranding:      &repository.PortalBranding{DB: db},
		ReportInbox:         &repository.ReportInbox{DB: db},
		ReportSendLog:       &repository.ReportSendLog{DB: db},
		RemoteBrowser:       &repository.RemoteBrowser{DB: db},
		ReportTemplate:      &repository.ReportTemplate{DB: db},
		Script:              &repository.Script{DB: db},
	}
}
