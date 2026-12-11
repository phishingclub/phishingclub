package seed

import (
	"context"
	"crypto/rand"
	"strings"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/app"
	"github.com/phishingclub/phishingclub/build"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/random"
	"github.com/phishingclub/phishingclub/repository"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// SchemaTables are the tables the install migrates, in migration order. The
// sqlite to postgres copy reads its table list from them too.
func SchemaTables() []any {
	return []any{
		&database.Asset{},
		&database.AssetHeader{},
		&database.Option{},
		&database.Company{},
		&database.APISender{},
		&database.APISenderHeader{},
		&database.Role{},
		&database.User{},
		&database.Session{},
		&database.Passkey{},
		&database.Recipient{},
		&database.RecipientGroup{},
		&database.RecipientGroupRecipient{},
		&database.Domain{},
		&database.Page{},
		&database.Proxy{},
		&database.SMTPHeader{},
		&database.SMTPConfiguration{},
		&database.Email{},
		&database.CampaignTemplate{},
		&database.CampaignTemplateLanguage{},
		&database.Campaign{},
		&database.CampaignTemplatePool{},
		&database.CampaignLanguageRoute{},
		&database.CampaignRecipientGroup{},
		&database.CampaignRecipient{},
		&database.Event{},
		&database.CampaignEvent{},
		&database.Attachment{},
		&database.EmailAttachment{},
		&database.AllowDeny{},
		&database.CampaignAllowDeny{},
		&database.AssetAllowDeny{},
		&database.Webhook{},
		&database.CampaignWebhook{},
		&database.Script{},
		&database.CampaignScript{},
		&database.Identifier{},
		&database.CampaignStats{},
		&database.OAuthProvider{},
		&database.OAuthState{},
		&database.MicrosoftDeviceCode{},
		&database.CompanyScimConfig{},
		&database.CompanyReportConfig{},
		&database.CampaignDefaults{},
		&database.CompanyPortalPolicy{},
		&database.CompanyPortalPolicyAllowDeny{},
		&database.PortalSession{},
		&database.CompanyPortalSSO{},
		&database.CompanyPortalSSODomain{},
		&database.PortalBranding{},
		&database.ReportSendLog{},
		&database.ReportInbox{},
		&database.ReportInboxMessage{},
		&database.RemoteBrowser{},
		&database.ReportTemplate{},
		&database.Registry{},
		&database.InstalledPackage{},
		&database.InstalledResource{},
		&database.InstalledPackageMember{},
		&database.RegistryPackageTag{},
		&database.ResourceTag{},
		&database.TagColor{},
		&database.Program{},
		&database.ProgramStep{},
		&database.ProgramRecipientGroup{},
		&database.ProgramEnrollment{},
		&database.ProgramCampaign{},
		&database.ProgramAllowDeny{},
		&database.ProgramWebhook{},
		&database.ProgramLanguageRoute{},
	}
}

// StartupMigration runs the schema build, the seeds and the data migrations
// that a server start of a production build runs, and nothing else: no
// development data and no exit of the process on an error, in every build.
// The sqlite to postgres copy runs it on the target after the commit.
func StartupMigration(db *gorm.DB, repositories *app.Repositories, logger *zap.SugaredLogger) error {
	return initialInstallAndSeed(db, repositories, logger, false)
}

// InitialInstallAndSeed installs the initial database migrations
func initialInstallAndSeed(
	db *gorm.DB,
	repositories *app.Repositories,
	logger *zap.SugaredLogger,
	usingSystemd bool,
) error {
	if err := MigrateSchema(db, logger); err != nil {
		return err
	}
	// seed settings levels default values
	err := SeedSettings(db, usingSystemd)
	if err != nil {
		return errs.Wrap(
			errors.Errorf("failed to seed log levels: %w", err),
		)
	}
	// seed user roles
	err = SeedRoles(repositories.Role)
	if err != nil {
		return errs.Wrap(
			errors.Errorf("failed to seed roles: %w", err),
		)
	}
	// seed events
	err = SeedEvents(db)
	if err != nil {
		return errs.Wrap(
			errors.Errorf("failed to seed events: %w", err),
		)
	}
	// seed identifiers
	err = SeedIdentifiers(db, repositories.Identifier)
	if err != nil {
		return errs.Wrap(
			errors.Errorf("failed to seed identifiers: %w", err),
		)
	}
	// seed default report template
	err = SeedReportTemplate(db)
	if err != nil {
		return errs.Wrap(
			errors.Errorf("failed to seed report template: %w", err),
		)
	}
	// run data migrations (idempotent - safe to run on every startup)
	err = migrate(db)
	if err != nil {
		return errs.Wrap(
			errors.Errorf("failed to run data migrations: %w", err),
		)
	}
	logCompanyUsersWithoutCompany(repositories.User, logger)
	return nil
}

// logCompanyUsersWithoutCompany warns about company admins that belong to no
// company. Their login is refused everywhere: the admin server takes no
// company admin and the portal only one of the company of its host.
func logCompanyUsersWithoutCompany(users *repository.User, logger *zap.SugaredLogger) {
	if users == nil {
		return
	}
	names, err := users.GetCompanyUsersWithoutCompany(context.Background())
	if err != nil {
		logger.Errorw("failed to check company admins without a company", "error", err)
		return
	}
	for _, name := range names {
		logger.Warnw("company admin without a company, its login is refused", "username", name)
	}
}

// MigrateSchema makes the tables, columns and indexes of the install and
// runs the extra migration of each table, without seeding any row. The
// install runs it first; the sqlite to postgres copy runs it alone on the
// empty target before it copies the rows.
func MigrateSchema(db *gorm.DB, logger *zap.SugaredLogger) error {
	tables := SchemaTables()

	// disable foreign key constraints temporarily for sqlite to allow table
	// recreation. postgres alters tables in place and needs no such step.
	isSQLite := database.IsSQLite(db)
	if isSQLite {
		logger.Debug("disabling foreign key constraints for migration")
		if err := db.Exec("PRAGMA foreign_keys = OFF").Error; err != nil {
			return errs.Wrap(errors.Errorf("failed to disable foreign keys: %w", err))
		}
	}

	// create tables
	logger.Debug("migrating tables")
	err := db.AutoMigrate(
		tables...,
	)
	if err != nil {
		// re-enable foreign keys before returning error
		if isSQLite {
			db.Exec("PRAGMA foreign_keys = ON")
		}
		return errs.Wrap(
			errors.Errorf("failed to migrate database: %w", err),
		)
	}

	// postgres only: the table of index ddl hashes is made by the first
	// ensureIndex, migrate it on every start like the tables above so an
	// existing one follows its entity too
	if database.IsPostgres(db) {
		if err := db.AutoMigrate(&database.SchemaIndexVersion{}); err != nil {
			return errs.Wrap(
				errors.Errorf("failed to migrate database: %w", err),
			)
		}
	}

	// re-enable foreign key constraints
	if isSQLite {
		logger.Debug("re-enabling foreign key constraints after migration")
		if err := db.Exec("PRAGMA foreign_keys = ON").Error; err != nil {
			return errs.Wrap(errors.Errorf("failed to re-enable foreign keys: %w", err))
		}
	}
	for _, table := range tables {
		t, ok := table.(database.Migrater)
		if !ok {
			// logger.Debugw("table has no extra migration", "table", table)
			continue
		}
		// logger.Debugw("running extra migration for table", "table", table)
		err := t.Migrate(db)
		if err != nil {
			return errs.Wrap(
				errors.Errorf("failed to run extra migration for table %T: %w", table, err),
			)
		}
	}
	return nil
}

func SeedSettings(
	db *gorm.DB,
	usingSystemd bool,
) error {
	// seed log levels
	if build.Flags.Production {
		err := seedLogLevels(db, "info", "silent")
		if err != nil {
			return err
		}
	} else {
		err := seedLogLevels(db, "info", "info")
		if err != nil {
			return err
		}
	}
	{
		id := uuid.New()
		var c int64
		res := db.
			Model(&database.Option{}).
			Where("key = ?", data.OptionKeyDBLogLevel).
			Count(&c)

		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		if c == 0 {
			res = db.Create(&database.Option{
				ID:    &id,
				Key:   data.OptionKeyDBLogLevel,
				Value: "info",
			})
			if res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
	}
	// seed max file size
	{
		id := uuid.New()
		var c int64
		res := db.
			Model(&database.Option{}).
			Where("key = ?", data.OptionKeyMaxFileUploadSizeMB).
			Count(&c)

		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		if c == 0 {
			res = db.Create(&database.Option{
				ID:    &id,
				Key:   data.OptionKeyMaxFileUploadSizeMB,
				Value: data.OptionValueKeyMaxFileUploadSizeMBDefault,
			})
			if res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
	}
	{
		// seed repeat offender threshold
		id := uuid.New()
		var c int64
		res := db.
			Model(&database.Option{}).
			Where("key = ?", data.OptionKeyRepeatOffenderMonths).
			Count(&c)

		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		if c == 0 {
			res = db.Create(&database.Option{
				ID:    &id,
				Key:   data.OptionKeyRepeatOffenderMonths,
				Value: "12", // Default to 12 months
			})
			if res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
	}
	{
		// seed the time zone option, empty is the server's own zone
		id := uuid.New()
		var c int64
		res := db.
			Model(&database.Option{}).
			Where("key = ?", data.OptionKeyTimeZone).
			Count(&c)
		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		if c == 0 {
			res = db.Create(&database.Option{
				ID:    &id,
				Key:   data.OptionKeyTimeZone,
				Value: "",
			})
			if res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
	}
	{
		// seed the report screenshot wait, no extra wait
		id := uuid.New()
		var c int64
		res := db.
			Model(&database.Option{}).
			Where("key = ?", data.OptionKeyReportScreenshotWait).
			Count(&c)
		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		if c == 0 {
			res = db.Create(&database.Option{
				ID:    &id,
				Key:   data.OptionKeyReportScreenshotWait,
				Value: "0",
			})
			if res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
	}
	{
		// seed sso option
		id := uuid.New()
		var c int64
		res := db.
			Model(&database.Option{}).
			Where("key = ?", data.OptionKeyAdminSSOLogin).
			Count(&c)

		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		if c == 0 {
			v, err := model.NewSSOOptionDefault().ToJSON()
			if err != nil {
				return errs.Wrap(err)
			}
			res = db.Create(&database.Option{
				ID:    &id,
				Key:   data.OptionKeyAdminSSOLogin,
				Value: string(v),
			})
			if res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
	}
	{
		// seed obfuscation template option
		id := uuid.New()
		var c int64
		res := db.
			Model(&database.Option{}).
			Where("key = ?", data.OptionKeyObfuscationTemplate).
			Count(&c)

		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		if c == 0 {
			res = db.Create(&database.Option{
				ID:    &id,
				Key:   data.OptionKeyObfuscationTemplate,
				Value: data.OptionValueObfuscationTemplateDefault,
			})
			if res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
	}
	{
		// seed display mode option
		// default to blackbox if option doesn't exist
		id := uuid.New()
		var c int64
		res := db.
			Model(&database.Option{}).
			Where("key = ?", data.OptionKeyDisplayMode).
			Count(&c)

		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		if c == 0 {
			res = db.Create(&database.Option{
				ID:    &id,
				Key:   data.OptionKeyDisplayMode,
				Value: data.OptionValueDisplayModeBlackbox,
			})
			if res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
	}
	{
		// seed using systemd option
		id := uuid.New()
		var c int64
		res := db.
			Model(&database.Option{}).
			Where("key = ?", data.OptionKeyUsingSystemd).
			Count(&c)

		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		isUsingSystemdStr := data.OptionValueUsingSystemdYes
		if !usingSystemd {
			isUsingSystemdStr = data.OptionValueUsingSystemdNo
		}
		if c == 0 {
			res = db.Create(&database.Option{
				ID:    &id,
				Key:   data.OptionKeyUsingSystemd,
				Value: isUsingSystemdStr,
			})
			if res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
	}
	{
		// seed auto-prune orphaned recipients option as JSON (disabled by default)
		id := uuid.New()
		var c int64
		res := db.
			Model(&database.Option{}).
			Where("key = ?", data.OptionKeyAutoPruneOrphanedRecipients).
			Count(&c)

		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		if c == 0 {
			defaultVal, err := model.NewAutoPruneOptionDefault().ToJSON()
			if err != nil {
				return errs.Wrap(err)
			}
			res = db.Create(&database.Option{
				ID:    &id,
				Key:   data.OptionKeyAutoPruneOrphanedRecipients,
				Value: string(defaultVal),
			})
			if res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
	}
	{
		// seed proxy cookie name
		id := uuid.New()
		var c int64
		res := db.
			Model(&database.Option{}).
			Where("key = ?", data.OptionKeyProxyCookieName).
			Count(&c)

		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		if c == 0 {
			// generate random 8-character cookie name
			b := make([]byte, 8)
			_, err := rand.Read(b)
			if err != nil {
				return errs.Wrap(err)
			}
			charset := "abcdefghijklmnopqrstuvwxyz"
			cookieName := ""
			for i := range b {
				cookieName += string(charset[int(b[i])%len(charset)])
			}
			res = db.Create(&database.Option{
				ID:    &id,
				Key:   data.OptionKeyProxyCookieName,
				Value: cookieName,
			})
			if res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
	}
	{
		// seed remote browser victim WS path - 12 random lowercase alphanumeric chars
		id := uuid.New()
		var c int64
		res := db.
			Model(&database.Option{}).
			Where("key = ?", data.OptionKeyRemoteBrowserWSPath).
			Count(&c)

		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		if c == 0 {
			b := make([]byte, 12)
			_, err := rand.Read(b)
			if err != nil {
				return errs.Wrap(err)
			}
			charset := "abcdefghijklmnopqrstuvwxyz0123456789"
			wsPath := ""
			for i := range b {
				wsPath += string(charset[int(b[i])%len(charset)])
			}
			res = db.Create(&database.Option{
				ID:    &id,
				Key:   data.OptionKeyRemoteBrowserWSPath,
				Value: wsPath,
			})
			if res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
	}
	{
		// seed report endpoint path
		id := uuid.New()
		var c int64
		res := db.
			Model(&database.Option{}).
			Where("key = ?", data.OptionKeyReportPath).
			Count(&c)

		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		if c == 0 {
			reportPath, err := random.GenerateRandomURLBase64Encoded(12)
			if err != nil {
				return errs.Wrap(err)
			}
			res = db.Create(&database.Option{
				ID:    &id,
				Key:   data.OptionKeyReportPath,
				Value: reportPath,
			})
			if res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
	}
	{
		// seed report PDF enabled (disabled by default)
		id := uuid.New()
		var c int64
		res := db.
			Model(&database.Option{}).
			Where("key = ?", data.OptionKeyReportPDFEnabled).
			Count(&c)
		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		if c == 0 {
			res = db.Create(&database.Option{
				ID:    &id,
				Key:   data.OptionKeyReportPDFEnabled,
				Value: "false",
			})
			if res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
	}
	return nil
}

// columnAddition adds a column the schema structs may already have made, as
// one whole statement per engine
type columnAddition struct {
	sqlite   string
	postgres string
}

// addColumn runs the statement of the engine. sqlite has no ADD COLUMN IF
// NOT EXISTS, so the error of a column that is there already is ignored;
// postgres skips such a column itself, so no failed statement is logged on
// every start.
func addColumn(db *gorm.DB, c columnAddition) error {
	if database.IsPostgres(db) {
		return db.Exec(c.postgres).Error
	}
	if err := db.Exec(c.sqlite).Error; err != nil {
		// column might already exist, ignore error
		errMsg := strings.ToLower(err.Error())
		if !strings.Contains(errMsg, "duplicate") && !strings.Contains(errMsg, "already exists") {
			return err
		}
	}
	return nil
}

// Migration migrates db
func migrate(db *gorm.DB) error {
	// migration for attachments.embedded_content
	// first add column as nullable
	if err := addColumn(db, columnAddition{
		sqlite:   `ALTER TABLE attachments ADD COLUMN embedded_content BOOLEAN`,
		postgres: `ALTER TABLE attachments ADD COLUMN IF NOT EXISTS embedded_content BOOLEAN`,
	}); err != nil {
		return errs.Wrap(err)
	}

	// update existing rows
	if err := db.Exec(`UPDATE attachments SET embedded_content = false WHERE embedded_content IS NULL`).Error; err != nil {
		return errs.Wrap(err)
	}

	// migration for email_attachments.is_inline
	// first add column as nullable
	if err := addColumn(db, columnAddition{
		sqlite:   `ALTER TABLE email_attachments ADD COLUMN is_inline BOOLEAN`,
		postgres: `ALTER TABLE email_attachments ADD COLUMN IF NOT EXISTS is_inline BOOLEAN`,
	}); err != nil {
		return errs.Wrap(err)
	}

	// update existing rows - default to false (regular attachments)
	if err := db.Exec(`UPDATE email_attachments SET is_inline = false WHERE is_inline IS NULL`).Error; err != nil {
		return errs.Wrap(err)
	}

	// migration for allow_denies.headers
	// first add column as nullable
	if err := addColumn(db, columnAddition{
		sqlite:   `ALTER TABLE allow_denies ADD COLUMN headers TEXT`,
		postgres: `ALTER TABLE allow_denies ADD COLUMN IF NOT EXISTS headers TEXT`,
	}); err != nil {
		return errs.Wrap(err)
	}

	// update existing rows to have empty string default
	if err := db.Exec(`UPDATE allow_denies SET headers = '' WHERE headers IS NULL`).Error; err != nil {
		return errs.Wrap(err)
	}

	// migration for converting single webhook to multiple webhooks
	// migrate existing campaigns with webhook_id to campaign_webhooks junction table
	// ON CONFLICT DO NOTHING makes this idempotent on re-runs without relying on
	// db-driver-specific error message strings
	if err := db.Exec(`
		INSERT INTO campaign_webhooks (campaign_id, webhook_id, webhook_include_data, webhook_events)
		SELECT id, webhook_id, webhook_include_data, webhook_events
		FROM campaigns
		WHERE webhook_id IS NOT NULL
		ON CONFLICT DO NOTHING
	`).Error; err != nil {
		return errs.Wrap(err)
	}

	// backfill companies.assets_key for rows created before the column existed
	// the column and its unique index are created by AutoMigrate; here we give
	// each existing company an unguessable slug for its asset folder
	var companiesWithoutKey []database.Company
	if err := db.Model(&database.Company{}).
		Where("assets_key IS NULL OR assets_key = ''").
		Find(&companiesWithoutKey).Error; err != nil {
		return errs.Wrap(err)
	}
	for _, c := range companiesWithoutKey {
		slug, err := random.GenerateRandomURLBase64Encoded(32)
		if err != nil {
			return errs.Wrap(err)
		}
		if err := db.Model(&database.Company{}).
			Where("id = ?", c.ID).
			Update("assets_key", slug).Error; err != nil {
			return errs.Wrap(err)
		}
	}

	// the portal has no TOTP recovery code, a company admin never keeps one
	users := &repository.User{DB: db}
	if err := users.ClearCompanyUserRecoveryCodes(context.Background()); err != nil {
		return errs.Wrap(err)
	}

	return nil
}
