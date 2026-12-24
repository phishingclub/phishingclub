//go:build dev

package seed

import (
	"context"
	"hash/fnv"
	"strconv"
	"strings"
	"time"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/app"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/password"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var DEV_PORTAL_DOMAIN = devDomain("portal")

// the development company portal: a company with the portal on at
// https://portal.test and a company admin with a known password and TOTP
// secret, so the portal dev server works against the real backend
const (
	DEV_PORTAL_COMPANY_NAME = "Portal Demo Corp"
	DEV_PORTAL_USERNAME     = "portaladmin"
	DEV_PORTAL_EMAIL        = "portaladmin@portal-demo.test"
	DEV_PORTAL_PASSWORD     = "portal-dev-password-1234"
	DEV_PORTAL_TOTP_SECRET  = "JBSWY3DPEHPK3PXP"
)

var DEV_PORTAL_SHARED_DOMAIN = devDomain("clients.portal")

// the development shared login host: a second company that signs in on
// https://clients.portal.test with its own company admin, same password
// and TOTP secret as the first
const (
	DEV_PORTAL_SHARED_COMPANY_NAME = "Shared Portal Corp"
	DEV_PORTAL_SHARED_USERNAME     = "sharedadmin"
	DEV_PORTAL_SHARED_EMAIL        = "sharedadmin@shared-demo.test"
)

// SeedDevelopmentPortal makes the development portal when it is missing,
// with recipients, campaigns and a program to read. It runs on every start
// of a development build and leaves what exists.
func SeedDevelopmentPortal(repositories *app.Repositories) error {
	if err := seedDevelopmentPortalLogin(repositories); err != nil {
		return err
	}
	if err := seedDevelopmentSharedPortal(repositories); err != nil {
		return err
	}
	return seedDevelopmentPortalData(repositories.Company.DB)
}

func seedDevelopmentPortalLogin(repositories *app.Repositories) error {
	ctx := context.Background()
	company, err := repositories.Company.GetByName(ctx, DEV_PORTAL_COMPANY_NAME)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return errors.Errorf("get portal company: %w", err)
	}
	var companyID uuid.UUID
	if company == nil {
		id := uuid.New()
		created, err := repositories.Company.Insert(ctx, &model.Company{
			ID:   nullable.NewNullableWithValue(id),
			Name: nullable.NewNullableWithValue(*vo.NewString64Must(DEV_PORTAL_COMPANY_NAME)),
		})
		if err != nil {
			return errors.Errorf("create portal company: %w", err)
		}
		companyID = *created
	} else {
		companyID = company.ID.MustGet()
	}

	domainName := vo.NewString255Must(DEV_PORTAL_DOMAIN)
	var domainID uuid.UUID
	domain, err := repositories.Domain.GetByName(ctx, domainName, &repository.DomainOption{})
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return errors.Errorf("get portal domain: %w", err)
	}
	if domain == nil {
		id := uuid.New()
		created, err := repositories.Domain.Insert(ctx, &model.Domain{
			ID:                  nullable.NewNullableWithValue(id),
			Name:                nullable.NewNullableWithValue(*domainName),
			Type:                nullable.NewNullableWithValue(*vo.NewString32Must(model.DomainTypePortal)),
			ManagedTLS:          nullable.NewNullableWithValue(true),
			HostWebsite:         nullable.NewNullableWithValue(false),
			PageContent:         nullable.NewNullableWithValue(*vo.NewOptionalString1MBMust("")),
			PageNotFoundContent: nullable.NewNullableWithValue(*vo.NewOptionalString1MBMust("")),
			RedirectURL:         nullable.NewNullableWithValue(*vo.NewOptionalString1024Must("")),
		})
		if err != nil {
			return errors.Errorf("create portal domain: %w", err)
		}
		domainID = *created
	} else {
		domainID = domain.ID.MustGet()
		if !domain.IsPortal() {
			// someone turned it into another type, leave it
			return nil
		}
	}

	if _, err := repositories.PortalPolicy.GetByCompanyID(ctx, &companyID); errors.Is(err, gorm.ErrRecordNotFound) {
		enabled := true
		named := model.PortalResultsNamed
		if _, err := repositories.PortalPolicy.Upsert(ctx, &companyID, &model.CompanyPortalPolicy{
			CompanyID:     &companyID,
			Enabled:       &enabled,
			DomainID:      &domainID,
			ResultsDetail: &named,
		}); err != nil {
			return errors.Errorf("create portal policy: %w", err)
		}
	} else if err != nil {
		return errors.Errorf("get portal policy: %w", err)
	}

	return seedDevPortalAdmin(ctx, repositories, companyID, DEV_PORTAL_USERNAME, DEV_PORTAL_EMAIL, DEV_PORTAL_DOMAIN)
}

// seedDevPortalAdmin makes a company admin with the dev password and TOTP
// secret when the username is free
func seedDevPortalAdmin(ctx context.Context, repositories *app.Repositories, companyID uuid.UUID, username, email, issuer string) error {
	if _, err := repositories.User.GetPortalLoginByUsername(ctx, username); err == nil {
		return nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return errors.Errorf("get portal admin: %w", err)
	}
	role, err := repositories.Role.GetByName(ctx, data.RoleCompanyUser)
	if err != nil {
		return errors.Errorf("get company admin role: %w", err)
	}
	hash, err := password.NewHasherWithDefaultValues().Hash(DEV_PORTAL_PASSWORD)
	if err != nil {
		return errors.Errorf("hash portal admin password: %w", err)
	}
	userID, err := repositories.User.Insert(ctx, &model.User{
		Name:                 nullable.NewNullableWithValue(*vo.NewUserFullnameMust("Portal Admin")),
		Username:             nullable.NewNullableWithValue(*vo.NewUsernameMust(username)),
		Email:                nullable.NewNullableWithValue(*vo.NewEmailMust(email)),
		RoleID:               nullable.NewNullableWithValue(role.ID),
		CompanyID:            nullable.NewNullableWithValue(companyID),
		RequirePasswordRenew: nullable.NewNullableWithValue(false),
	}, hash, "")
	if err != nil {
		return errors.Errorf("create portal admin: %w", err)
	}
	if err := repositories.User.SetupTOTP(ctx, userID, DEV_PORTAL_TOTP_SECRET, "",
		"otpauth://totp/"+issuer+":"+email+"?secret="+DEV_PORTAL_TOTP_SECRET+"&issuer="+issuer, false); err != nil {
		return errors.Errorf("set portal admin totp: %w", err)
	}
	if err := repositories.User.EnableTOTP(ctx, userID); err != nil {
		return errors.Errorf("enable portal admin totp: %w", err)
	}
	return nil
}

// seedDevelopmentSharedPortal makes the shared login host and a company on
// it when no shared login host is set. A shared host set to another domain
// is left as it is.
func seedDevelopmentSharedPortal(repositories *app.Repositories) error {
	ctx := context.Background()
	global, err := repositories.PortalPolicy.GetByCompanyID(ctx, nil)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return errors.Errorf("get global portal policy: %w", err)
	}
	domainName := vo.NewString255Must(DEV_PORTAL_SHARED_DOMAIN)
	domain, err := repositories.Domain.GetByName(ctx, domainName, &repository.DomainOption{})
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return errors.Errorf("get shared portal domain: %w", err)
	}
	var domainID uuid.UUID
	if domain == nil {
		id := uuid.New()
		created, err := repositories.Domain.Insert(ctx, &model.Domain{
			ID:                  nullable.NewNullableWithValue(id),
			Name:                nullable.NewNullableWithValue(*domainName),
			Type:                nullable.NewNullableWithValue(*vo.NewString32Must(model.DomainTypePortal)),
			ManagedTLS:          nullable.NewNullableWithValue(true),
			HostWebsite:         nullable.NewNullableWithValue(false),
			PageContent:         nullable.NewNullableWithValue(*vo.NewOptionalString1MBMust("")),
			PageNotFoundContent: nullable.NewNullableWithValue(*vo.NewOptionalString1MBMust("")),
			RedirectURL:         nullable.NewNullableWithValue(*vo.NewOptionalString1024Must("")),
		})
		if err != nil {
			return errors.Errorf("create shared portal domain: %w", err)
		}
		domainID = *created
	} else {
		domainID = domain.ID.MustGet()
		if !domain.IsPortal() {
			return nil
		}
	}
	switch {
	case global == nil || global.SharedDomainID == nil:
		if _, err := repositories.PortalPolicy.GetByDomainID(ctx, &domainID); err == nil {
			// a company uses it as its own login host, leave it
			return nil
		}
		if err := repositories.PortalPolicy.SetSharedDomainID(ctx, &domainID); err != nil {
			return errors.Errorf("set shared portal login host: %w", err)
		}
	case *global.SharedDomainID != domainID:
		return nil
	}

	company, err := repositories.Company.GetByName(ctx, DEV_PORTAL_SHARED_COMPANY_NAME)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return errors.Errorf("get shared portal company: %w", err)
	}
	var companyID uuid.UUID
	if company == nil {
		created, err := repositories.Company.Insert(ctx, &model.Company{
			ID:   nullable.NewNullableWithValue(uuid.New()),
			Name: nullable.NewNullableWithValue(*vo.NewString64Must(DEV_PORTAL_SHARED_COMPANY_NAME)),
		})
		if err != nil {
			return errors.Errorf("create shared portal company: %w", err)
		}
		companyID = *created
	} else {
		companyID = company.ID.MustGet()
	}
	if _, err := repositories.PortalPolicy.GetByCompanyID(ctx, &companyID); errors.Is(err, gorm.ErrRecordNotFound) {
		named := model.PortalResultsNamed
		if _, err := repositories.PortalPolicy.Upsert(ctx, &companyID, &model.CompanyPortalPolicy{
			Enabled:       ptr(true),
			UseSharedHost: ptr(true),
			ResultsDetail: &named,
		}); err != nil {
			return errors.Errorf("create shared portal policy: %w", err)
		}
	} else if err != nil {
		return errors.Errorf("get shared portal policy: %w", err)
	}
	return seedDevPortalAdmin(ctx, repositories, companyID, DEV_PORTAL_SHARED_USERNAME, DEV_PORTAL_SHARED_EMAIL, DEV_PORTAL_SHARED_DOMAIN)
}

// the people of the development portal company: first name, last name,
// department and position
var devPortalPeople = [][4]string{
	{"Anna", "Berg", "Finance", "Controller"},
	{"Jonas", "Holm", "Finance", "Accountant"},
	{"Maria", "Lund", "Finance", "Accountant"},
	{"Peter", "Dahl", "Finance", "Payroll specialist"},
	{"Sofie", "Krogh", "Finance", "Head of finance"},
	{"Lars", "Moller", "Finance", "Accounts payable"},
	{"Emma", "Vang", "Sales", "Account manager"},
	{"Oliver", "Bach", "Sales", "Account manager"},
	{"Ida", "Friis", "Sales", "Sales assistant"},
	{"Noah", "Juhl", "Sales", "Head of sales"},
	{"Clara", "Storm", "Sales", "Key account manager"},
	{"William", "Kjaer", "Sales", "Inside sales"},
	{"Freja", "Lind", "IT", "System administrator"},
	{"Lucas", "Bang", "IT", "Developer"},
	{"Alma", "Skov", "IT", "Service desk"},
	{"Victor", "Ravn", "IT", "Head of IT"},
	{"Ella", "Bruun", "IT", "Developer"},
	{"Karl", "Hald", "HR", "HR partner"},
	{"Nora", "Winther", "HR", "Recruiter"},
	{"Hugo", "Lauridsen", "HR", "Head of HR"},
	{"Laura", "Thorsen", "HR", "HR assistant"},
	{"Felix", "Dam", "Operations", "Warehouse lead"},
	{"Agnes", "Holt", "Operations", "Logistics planner"},
	{"Oscar", "Lykke", "Operations", "Facility manager"},
}

// devPortalRates are the outcome rates in percent of a seeded send
type devPortalRates struct{ read, clicked, submitted, reported int }

// seedDevelopmentPortalData fills the development portal company with
// recipients, groups, closed, active and upcoming campaigns and a running
// program, when the company has no recipients yet. The times are stored as
// RFC 3339 text, as the app stores them.
func seedDevelopmentPortalData(db *gorm.DB) error {
	var company database.Company
	if err := db.Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: DEV_PORTAL_COMPANY_NAME}).
		First(&company).Error; err != nil {
		return errors.Errorf("get portal company: %w", err)
	}
	companyID := company.ID
	var people int64
	if err := db.Model(&database.Recipient{}).
		Where(clause.Eq{Column: clause.Column{Name: "company_id"}, Value: companyID.String()}).
		Count(&people).Error; err != nil {
		return errors.Errorf("count portal recipients: %w", err)
	}
	if people > 0 {
		return nil
	}
	var templates []database.CampaignTemplate
	if err := db.Where(clause.Eq{Column: clause.Column{Name: "company_id"}, Value: nil}).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "name"}}).
		Limit(2).Find(&templates).Error; err != nil {
		return errors.Errorf("get templates: %w", err)
	}
	if len(templates) == 0 {
		return nil
	}
	second := templates[0].ID
	if len(templates) > 1 {
		second = templates[1].ID
	}
	now := time.Now().UTC().Truncate(time.Minute)
	ts := func(d time.Duration) string { return utils.RFC3339UTC(now.Add(d)) }
	day := 24 * time.Hour

	return db.Transaction(func(tx *gorm.DB) error {
		// create stores a row of the model, filling the times it has
		create := func(model any, row map[string]any) error {
			stmt := &gorm.Statement{DB: tx}
			if err := stmt.Parse(model); err != nil {
				return err
			}
			if stmt.Schema.LookUpField("created_at") == nil {
				delete(row, "created_at")
			} else if _, ok := row["created_at"]; !ok {
				row["created_at"] = ts(-120 * day)
			}
			if _, ok := row["updated_at"]; !ok && stmt.Schema.LookUpField("updated_at") != nil {
				row["updated_at"] = row["created_at"]
			}
			return tx.Model(model).Create(row).Error
		}
		recipients := make([]uuid.UUID, len(devPortalPeople))
		departments := make([]string, len(devPortalPeople))
		allStaff, finance := uuid.New(), uuid.New()
		for _, g := range []struct {
			id   uuid.UUID
			name string
		}{{allStaff, "All staff"}, {finance, "Finance team"}} {
			if err := create(&database.RecipientGroup{}, map[string]any{
				"id": g.id.String(), "name": g.name, "company_id": companyID.String(),
			}); err != nil {
				return errors.Errorf("create portal group: %w", err)
			}
		}
		for i, p := range devPortalPeople {
			id := uuid.New()
			recipients[i], departments[i] = id, p[2]
			if err := create(&database.Recipient{}, map[string]any{
				"id": id.String(), "first_name": p[0], "last_name": p[1], "department": p[2], "position": p[3],
				"email": strings.ToLower(p[0]+"."+p[1]) + "@portal-demo.test",
				"city":  "Copenhagen", "country": "Denmark", "company_id": companyID.String(),
			}); err != nil {
				return errors.Errorf("create portal recipient: %w", err)
			}
			groups := []uuid.UUID{allStaff}
			if p[2] == "Finance" {
				groups = append(groups, finance)
			}
			for _, g := range groups {
				if err := create(&database.RecipientGroupRecipient{}, map[string]any{
					"recipient_id": id.String(), "recipient_group_id": g.String(),
				}); err != nil {
					return errors.Errorf("add portal group member: %w", err)
				}
			}
		}

		// sends stores a send to every person at sentAt with events after it
		// by the rates; the salt varies who does what
		sends := func(campaignID, templateID uuid.UUID, sentAt time.Duration, salt int, rates devPortalRates, training bool) (map[string]int, error) {
			counts := map[string]int{}
			for i, rid := range recipients {
				crID := uuid.New()
				if err := create(&database.CampaignRecipient{}, map[string]any{
					"id": crID.String(), "campaign_id": campaignID.String(), "recipient_id": rid.String(),
					"campaign_template_id": templateID.String(), "department": departments[i],
					"position": devPortalPeople[i][3], "send_at": ts(sentAt), "sent_at": ts(sentAt),
					"lure_code":  strings.ReplaceAll(crID.String(), "-", "")[:12],
					"created_at": ts(sentAt - time.Hour),
				}); err != nil {
					return nil, errors.Errorf("create portal send: %w", err)
				}
				roll := func(k int) int {
					h := fnv.New32a()
					_, _ = h.Write([]byte(strconv.Itoa(i) + "/" + strconv.Itoa(salt) + "/" + strconv.Itoa(k)))
					return int(h.Sum32() % 100)
				}
				events := []struct {
					name string
					at   time.Duration
				}{{data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_SENT, 0}}
				read := roll(1) < rates.read
				if read {
					events = append(events, struct {
						name string
						at   time.Duration
					}{data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ, 20 * time.Minute})
				}
				if read && roll(2) < rates.clicked {
					name := data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED
					if training {
						name = data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_STARTED
					}
					events = append(events, struct {
						name string
						at   time.Duration
					}{name, 35 * time.Minute})
					if roll(3) < rates.submitted*100/max(rates.clicked, 1) {
						name := data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA
						if training {
							name = data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_COMPLETED
						}
						events = append(events, struct {
							name string
							at   time.Duration
						}{name, 38 * time.Minute})
					}
				}
				if !training && roll(4) < rates.reported {
					events = append(events, struct {
						name string
						at   time.Duration
					}{data.EVENT_CAMPAIGN_RECIPIENT_REPORTED, 50 * time.Minute})
				}
				for _, e := range events {
					counts[e.name]++
					eventID := cache.EventIDByName[e.name]
					if eventID == nil {
						return nil, errors.Errorf("no event %s", e.name)
					}
					if err := create(&database.CampaignEvent{}, map[string]any{
						"id": uuid.New().String(), "campaign_id": campaignID.String(), "recipient_id": rid.String(),
						"event_id": eventID.String(), "company_id": companyID.String(), "data": "",
						"ip_address": "203.0.113." + strconv.Itoa(10+i),
						"user_agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0 Safari/537.36",
						"created_at": ts(sentAt + e.at),
					}); err != nil {
						return nil, errors.Errorf("create portal event: %w", err)
					}
				}
			}
			return counts, nil
		}

		campaigns := []struct {
			name             string
			start, end       time.Duration
			closed           *time.Duration
			training         bool
			rates            devPortalRates
			template         *uuid.UUID
			withoutRecipient bool
		}{
			{name: "Invoice overdue notice", start: -70 * day, end: -68 * day, closed: ptr(-60 * day), rates: devPortalRates{72, 34, 13, 30}, template: templates[0].ID},
			{name: "Shared document request", start: -35 * day, end: -33 * day, closed: ptr(-28 * day), rates: devPortalRates{68, 25, 9, 42}, template: second},
			{name: "Security basics module", start: -20 * day, end: -19 * day, closed: ptr(-15 * day), training: true, rates: devPortalRates{80, 70, 55, 0}, template: templates[0].ID},
			{name: "Password expiry warning", start: -12 * day, end: -10 * day, closed: ptr(-6 * day), rates: devPortalRates{75, 17, 5, 54}, template: second},
			{name: "Parcel delivery update", start: -1 * day, end: 2 * day, rates: devPortalRates{50, 15, 4, 25}, template: templates[0].ID},
			{name: "Benefits enrollment", start: 6 * day, end: 8 * day, template: second, withoutRecipient: true},
		}
		for i, c := range campaigns {
			id := uuid.New()
			row := map[string]any{
				"id": id.String(), "name": c.name, "company_id": companyID.String(),
				"campaign_template_id": c.template.String(), "send_start_at": ts(c.start), "send_end_at": ts(c.end),
				"is_training": c.training, "created_at": ts(c.start - 3*day),
			}
			if c.closed != nil {
				row["closed_at"] = ts(*c.closed)
				row["close_at"] = ts(*c.closed)
			}
			if err := create(&database.Campaign{}, row); err != nil {
				return errors.Errorf("create portal campaign: %w", err)
			}
			if err := create(&database.CampaignRecipientGroup{}, map[string]any{
				"campaign_id": id.String(), "recipient_group_id": allStaff.String(),
			}); err != nil {
				return errors.Errorf("link portal campaign group: %w", err)
			}
			if c.withoutRecipient {
				continue
			}
			counts, err := sends(id, *c.template, c.start+time.Duration(i)*time.Hour, i, c.rates, c.training)
			if err != nil {
				return err
			}
			if c.closed == nil {
				continue
			}
			sent := len(recipients)
			if err := create(&database.CampaignStats{}, map[string]any{
				"id": uuid.New().String(), "campaign_id": id.String(), "campaign_name": c.name,
				"company_id": companyID.String(), "campaign_start_date": ts(c.start),
				"campaign_end_date": ts(c.end), "campaign_closed_at": ts(*c.closed), "is_training": c.training,
				"total_recipients": sent, "emails_sent": sent,
				"tracking_pixel_loaded": counts[data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ],
				"website_visits":        counts[data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED],
				"data_submissions":      counts[data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA],
				"reported":              counts[data.EVENT_CAMPAIGN_RECIPIENT_REPORTED],
				"training_started":      counts[data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_STARTED],
				"training_completed":    counts[data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_COMPLETED],
				"template_name":         "", "created_at": ts(*c.closed),
			}); err != nil {
				return errors.Errorf("create portal stats: %w", err)
			}
		}

		// a monthly program with two steps, three rounds sent so far
		programID := uuid.New()
		if err := create(&database.Program{}, map[string]any{
			"id": programID.String(), "name": "Monthly phishing program", "company_id": companyID.String(),
			"order_mode": "sequential", "loop_mode": "loop", "step_interval_minutes": 30 * 24 * 60,
			"time_zone": "Europe/Copenhagen", "start_at": ts(-95 * day), "started_at": ts(-95 * day),
			"created_at": ts(-100 * day),
		}); err != nil {
			return errors.Errorf("create portal program: %w", err)
		}
		if err := create(&database.ProgramRecipientGroup{}, map[string]any{
			"program_id": programID.String(), "recipient_group_id": allStaff.String(),
		}); err != nil {
			return errors.Errorf("link portal program group: %w", err)
		}
		steps := []uuid.UUID{uuid.New(), uuid.New()}
		for i, step := range steps {
			template := templates[0].ID
			if i == 1 {
				template = second
			}
			if err := create(&database.ProgramStep{}, map[string]any{
				"id": step.String(), "program_id": programID.String(), "campaign_template_id": template.String(),
				"position": i,
			}); err != nil {
				return errors.Errorf("create portal program step: %w", err)
			}
		}
		rounds := []struct {
			step, loop int
			at         time.Duration
			rates      devPortalRates
		}{
			{0, 0, -90 * day, devPortalRates{70, 30, 12, 28}},
			{1, 0, -60 * day, devPortalRates{72, 22, 8, 40}},
			{0, 1, -30 * day, devPortalRates{74, 14, 4, 52}},
		}
		for i, r := range rounds {
			hidden := uuid.New()
			template := templates[0].ID
			if r.step == 1 {
				template = second
			}
			if err := create(&database.Campaign{}, map[string]any{
				"id": hidden.String(), "name": "Monthly phishing program step " + strconv.Itoa(i+1),
				"company_id": companyID.String(), "program_id": programID.String(),
				"campaign_template_id": template.String(), "send_start_at": ts(r.at), "created_at": ts(r.at - day),
			}); err != nil {
				return errors.Errorf("create portal program campaign: %w", err)
			}
			if err := create(&database.ProgramCampaign{}, map[string]any{
				"id": uuid.New().String(), "program_id": programID.String(), "program_step_id": steps[r.step].String(),
				"loop_index": r.loop, "campaign_id": hidden.String(), "created_at": ts(r.at - day),
			}); err != nil {
				return errors.Errorf("link portal program campaign: %w", err)
			}
			if _, err := sends(hidden, *template, r.at, 10+i, r.rates, false); err != nil {
				return err
			}
		}
		for i, rid := range recipients {
			if err := create(&database.ProgramEnrollment{}, map[string]any{
				"id": uuid.New().String(), "program_id": programID.String(), "recipient_id": rid.String(),
				"status": "active", "position": 1, "loop_count": 1, "round_start_at": ts(-30 * day),
				"next_due_at": ts(10*day + time.Duration(i)*time.Hour), "last_send_at": ts(-30 * day),
				"last_step_id": steps[0].String(), "created_at": ts(-95 * day),
			}); err != nil {
				return errors.Errorf("create portal enrollment: %w", err)
			}
		}
		return nil
	})
}

func ptr[T any](v T) *T { return &v }
