package repository

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
)

// TestSortColumnKinds checks the kind every allowlisted sort and search
// column has by its name, see kindOfColumn, against its postgres column type.
// postgres sorts text by LOWER and casts other columns to text for a search,
// so a wrong kind fails a query.
func TestSortColumnKinds(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "kinds.db"))
	if err != nil {
		t.Fatal(err)
	}
	models := map[string]any{
		database.ALLOW_DENY_TABLE:              &database.AllowDeny{},
		database.ASSET_TABLE:                   &database.Asset{},
		database.API_SENDER_TABLE:              &database.APISender{},
		database.ATTACHMENT_TABLE:              &database.Attachment{},
		database.CAMPAIGN_TEMPLATE_TABLE:       &database.CampaignTemplate{},
		database.CAMPAIGN_RECIPIENT_TABLE_NAME: &database.CampaignRecipient{},
		database.DOMAIN_TABLE:                  &database.Domain{},
		database.EMAIL_TABLE:                   &database.Email{},
		database.OAUTH_PROVIDER_TABLE:          &database.OAuthProvider{},
		database.PAGE_TABLE:                    &database.Page{},
		database.CAMPAIGN_TABLE:                &database.Campaign{},
		database.CAMPAIGN_EVENT_TABLE:          &database.CampaignEvent{},
		database.EVENT_TABLE:                   &database.Event{},
		database.COMPANY_TABLE:                 &database.Company{},
		database.IDENTIFIER_TABLE:              &database.Identifier{},
		database.PROXY_TABLE:                   &database.Proxy{},
		database.RECIPIENT_GROUP_TABLE:         &database.RecipientGroup{},
		database.SMTP_CONFIGURATION_TABLE:      &database.SMTPConfiguration{},
		database.RECIPIENT_TABLE:               &database.Recipient{},
		database.REPORT_TEMPLATE_TABLE:         &database.ReportTemplate{},
		database.REMOTE_BROWSER_TABLE:          &database.RemoteBrowser{},
		database.PROGRAM_TABLE:                 &database.Program{},
		database.PROGRAM_ENROLLMENT_TABLE:      &database.ProgramEnrollment{},
		database.SESSION_TABLE:                 &database.Session{},
		database.USER_TABLE:                    &database.User{},
		database.REPORT_SEND_LOG_TABLE:         &database.ReportSendLog{},
		database.WEBHOOK_TABLE:                 &database.Webhook{},
		database.SCRIPT_TABLE:                  &database.Script{},
	}
	// the aliases the allowlists sort joined tables under
	aliases := map[string]string{
		"before_landing_page":           database.PAGE_TABLE,
		"landing_page":                  database.PAGE_TABLE,
		"after_landing_page":            database.PAGE_TABLE,
		ProgramEnrollmentRecipientAlias: database.RECIPIENT_TABLE,
		recipientProgramAlias:           database.PROGRAM_TABLE,
	}
	allowlists := sortAndSearchAllowlists()
	types := map[string]map[string]string{}
	columnType := func(table, column string) (string, bool) {
		if _, ok := types[table]; !ok {
			model, ok := models[table]
			if !ok {
				t.Fatalf("no model for table %s, add it to the test", table)
			}
			if err := db.AutoMigrate(model); err != nil {
				t.Fatalf("migrate %s: %v", table, err)
			}
			columns, err := db.Migrator().ColumnTypes(model)
			if err != nil {
				t.Fatalf("column types of %s: %v", table, err)
			}
			types[table] = map[string]string{}
			for _, c := range columns {
				types[table][c.Name()] = strings.ToUpper(c.DatabaseTypeName())
			}
		}
		v, ok := types[table][column]
		return v, ok
	}
	checked := 0
	for list, tokens := range allowlists {
		for _, token := range tokens {
			column, ok := parseColumnToken(token)
			if !ok {
				t.Fatalf("%s: %q is no plain column", list, token)
			}
			if column.Table == "" {
				// computed, such as is_repeat_offender, sorted on its own path
				continue
			}
			table := column.Table
			if real, ok := aliases[table]; ok {
				table = real
			}
			dbType, ok := columnType(table, column.Name)
			if !ok {
				// a pre existing allowlist entry without a column fails the
				// same way on sqlite, it is not a dialect matter
				t.Logf("%s: %s.%s has no column", list, table, column.Name)
				continue
			}
			want := columnOther
			switch dbType {
			case "TEXT", "VARCHAR", "BPCHAR", "CHARACTER VARYING":
				want = columnText
			case "TIMESTAMPTZ", "TIMESTAMP", "DATE":
				want = columnTime
			case "BOOL", "BOOLEAN":
				want = columnBool
			}
			checked++
			if got := kindOfColumn(column.Name); got != want {
				t.Errorf("%s: %s.%s is %s, kind %d, want %d", list, table, column.Name, dbType, got, want)
			}
		}
	}
	if checked < 100 {
		t.Fatalf("only %d columns checked", checked)
	}
	t.Logf("%d allowlisted columns checked", checked)
}

// sortAndSearchAllowlists are the allowlists of the sort and search columns
func sortAndSearchAllowlists() map[string][]string {
	return map[string][]string{
		"allowDeny":                 allowDenyAllowColumns,
		"asset":                     assetAllowedColumns,
		"apiSender":                 apiSenderAllowedColumns,
		"attachment":                attachmentAllowedColumns,
		"campaignTemplate":          allowdCampaignTemplatesColumns,
		"campaignRecipient":         allowedCampaignRecipientColumns,
		"domain":                    domainAllowedColumns,
		"email":                     allowedEmailOrderBy,
		"oauthProvider":             oauthProviderAllowedColumns,
		"page":                      pageAllowedColumns,
		"campaign":                  allowedCampaignColumns,
		"campaignEvent":             allowedCampaginEventColumns,
		"campaignEventView":         allowedCampaginEventViewColumns,
		"company":                   companyAllowedColumns,
		"identifier":                identifierAllowedColumns,
		"proxy":                     proxyAllowedColumns,
		"recipientGroup":            RecipientGroupAllowedColumns,
		"smtp":                      allowedSMTPConfigurationsSortBy,
		"recipient":                 allowdRecipientColumns,
		"recipientGetAll":           allowdGetAllColumns,
		"recipientCampaignEvent":    allowdRecipientCampaignEventColumns,
		"reportTemplate":            reportTemplateAllowedColumns,
		"remoteBrowser":             remoteBrowserAllowedColumns,
		"program":                   allowedProgramColumns,
		"session":                   sessionAllowedColumns,
		"user":                      userAllowedColumns,
		"reportSendLog":             reportSendLogAllowedColumns,
		"webhook":                   webhookAllowedColumns,
		"userSession":               allowedSessionColumns,
		"script":                    scriptAllowedColumns,
		"programEnrollment":         allowedProgramEnrollmentColumns,
		"programAudience":           allowedProgramAudienceColumns,
		"programSearch":             assignTableToColumns(database.PROGRAM_TABLE, append([]string{}, programSearchColumns...)),
		"programPeopleRecipientRow": {TableColumn(recipientProgramAlias, "name")},
	}
}

// TestAllowlistTokensParse checks that every allowlisted sort and search
// column is a plain column token on both engines: the sort and search terms
// are built from the parsed column, a token that is not one is refused
func TestAllowlistTokensParse(t *testing.T) {
	lists := sortAndSearchAllowlists()
	lists["controllerDefaults"] = []string{"name", "created_at", "updated_at"}
	n := 0
	for list, tokens := range lists {
		for _, token := range tokens {
			n++
			if _, ok := parseColumnToken(token); !ok {
				t.Errorf("%s: %q is no plain column", list, token)
			}
		}
	}
	if n < 100 {
		t.Fatalf("only %d tokens checked", n)
	}
}
