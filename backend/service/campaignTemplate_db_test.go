package service

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func TestCampaignTemplateRemoveDomainAudit(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "tpl.db") + "?_busy_timeout=5000"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.CampaignTemplate{}, &database.CampaignTemplateLanguage{}, &database.Campaign{}, &database.CampaignTemplatePool{}, &database.CampaignLanguageRoute{}); err != nil {
		t.Fatal(err)
	}
	auditLogger, buf := bufferLogger(zapcore.InfoLevel)
	svc := &CampaignTemplate{
		Common:                     Common{Logger: zap.NewNop().Sugar(), AuditLogger: auditLogger},
		CampaignTemplateRepository: &repository.CampaignTemplate{DB: db},
		CampaignRepository:         &repository.Campaign{DB: db},
	}
	session := adminSession(uuid.New(), data.RoleSuperAdministrator)
	domainID := uuid.New()
	if err := svc.RemoveDomainByDomainID(context.Background(), session, &domainID); err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if err := svc.RemoveDomainByDomainID(context.Background(), session, &domainID); err == nil {
		t.Fatal("expected a closed database to fail")
	}
	out := buf.String()
	if strings.Count(out, `"name":"CampaignTemplate.RemoveDomainByDomainID"`) != 2 ||
		!strings.Contains(out, `"result":"success"`) || !strings.Contains(out, `"result":"failed"`) {
		t.Fatalf("expected one success and one failed event: %q", out)
	}
}

// TestTemplateTrainingChangeAllowedInProgram checks a template may become
// training while it is the only template of an open program that is not
// training, since a program may hold only training templates, and that the
// kind is kept while the program has started and is not closed
func TestTemplateTrainingChangeAllowedInProgram(t *testing.T) {
	f := newPoolFixture(t)
	if err := f.db.AutoMigrate(&database.Program{}, &database.ProgramStep{}, &database.Page{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	tmplSvc := f.svc.CampaignTemplateService
	tmplSvc.ProgramRepository = &repository.Program{DB: f.db}

	id := uuid.New()
	if err := f.db.Create(&database.Program{ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "Lonely program"}).Error; err != nil {
		t.Fatalf("create program: %v", err)
	}
	only := f.template(templateOpts{})
	training := f.template(templateOpts{training: true})
	for i, templateID := range []uuid.UUID{only, training} {
		stepID, tid := uuid.New(), templateID
		if err := f.db.Create(&database.ProgramStep{
			ID: &stepID, CreatedAt: &f.now, UpdatedAt: &f.now,
			ProgramID: &id, CampaignTemplateID: &tid, Position: i,
		}).Error; err != nil {
			t.Fatalf("create step: %v", err)
		}
	}
	// a training template needs a landing page and an after landing page,
	// so the template gets both and the update goes through
	pages := map[string]uuid.UUID{}
	for _, column := range []string{"landing_page_id", "after_landing_page_id"} {
		pageID := uuid.New()
		if err := f.db.Create(&database.Page{ID: &pageID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: column, Content: "page"}).Error; err != nil {
			t.Fatalf("create page: %v", err)
		}
		if err := f.db.Model(&database.CampaignTemplate{}).Where("id = ?", only).Update(column, pageID).Error; err != nil {
			t.Fatalf("set %s: %v", column, err)
		}
		pages[column] = pageID
	}
	err := tmplSvc.UpdateByID(f.ctx, f.session, &only, &model.CampaignTemplate{
		IsTraining: nullable.NewNullableWithValue(true),
	})
	if err != nil {
		t.Fatalf("a template of an open program must be allowed to become training: %v", err)
	}
	var stored database.CampaignTemplate
	if err := f.db.Where("id = ?", only).First(&stored).Error; err != nil {
		t.Fatalf("load template: %v", err)
	}
	if !stored.IsTraining {
		t.Fatal("the template must now be training")
	}
	if stored.LandingPageID == nil || *stored.LandingPageID != pages["landing_page_id"] ||
		stored.AfterLandingPageID == nil || *stored.AfterLandingPageID != pages["after_landing_page_id"] {
		t.Fatal("the update must keep the pages of the template")
	}

	// once the program has started its campaigns hold the settings they were
	// made with, so the template kind can not change until it is closed
	if err := f.db.Model(&database.Program{}).Where("id = ?", id).Update("started_at", f.now).Error; err != nil {
		t.Fatalf("start program: %v", err)
	}
	err = tmplSvc.UpdateByID(f.ctx, f.session, &only, &model.CampaignTemplate{
		IsTraining: nullable.NewNullableWithValue(false),
	})
	if err == nil {
		t.Fatal("the kind of a template of a started program must not change")
	}
	if err := f.db.Model(&database.Program{}).Where("id = ?", id).Update("closed_at", f.now).Error; err != nil {
		t.Fatalf("close program: %v", err)
	}
	err = tmplSvc.UpdateByID(f.ctx, f.session, &only, &model.CampaignTemplate{
		IsTraining: nullable.NewNullableWithValue(false),
	})
	if err != nil {
		t.Fatalf("the kind of a template of a closed program may change: %v", err)
	}
}

// TestTemplateUpdatesConcurrent saves the languages of one template from
// several connections at once, many times: every save succeeds and the
// stored rows are the set of one save, never a mix and never a duplicate
// language. On postgres the stored page read of an update locks the template
// row, so an update reads what the one before it stored.
func TestTemplateUpdatesConcurrent(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	f := newTemplateLanguageFixture(t)
	id := f.createTemplate(f.languageTemplate(&f.c1, f.row("de", &f.c1)))
	sets := [][]string{{"de", "fr"}, {"de", "it"}, {"da", "fr"}, {"nl"}}
	rows := make([][]*model.CampaignTemplateLanguage, len(sets))
	for i, set := range sets {
		for _, code := range set {
			rows[i] = append(rows[i], f.row(code, &f.c1))
		}
	}
	for round := 0; round < 10; round++ {
		var wg sync.WaitGroup
		errs := make([]error, len(sets))
		for i := range sets {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				errs[i] = f.repo.UpdateByID(f.ctx, &id, &model.CampaignTemplate{
					Languages: nullable.NewNullableWithValue(rows[i]),
				})
			}(i)
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d save %d: %v", round, i, err)
			}
		}
		got := codes(f.storedLanguages(id))
		ok := false
		for _, set := range sets {
			sorted := append([]string(nil), set...)
			if got == joinSorted(sorted) {
				ok = true
			}
		}
		if !ok {
			t.Fatalf("round %d stored %q, not one of the saves", round, got)
		}
	}
}

func joinSorted(codes []string) string {
	sort.Strings(codes)
	return strings.Join(codes, ",")
}

// openCampaign stores an open campaign on templateID with language routing set
// to fallback (off when empty) and one recipient row per given stamp
func (f *templateLanguageFixture) openCampaign(templateID uuid.UUID, fallback string, programID *uuid.UUID, stamps ...string) uuid.UUID {
	f.t.Helper()
	campaignID := uuid.New()
	c := &database.Campaign{
		ID: &campaignID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "campaign " + campaignID.String()[:8],
		SortField: "email", SortOrder: "asc", CampaignTemplateID: &templateID, ProgramID: programID,
		CompanyID: f.templateCompany(templateID),
	}
	if fallback != "" {
		c.LanguageRouteBy = "country"
		c.LanguageDefault = fallback
	}
	f.create(c)
	for _, code := range stamps {
		code := code
		rowID, recipientID := uuid.New(), uuid.New()
		f.create(&database.CampaignRecipient{
			ID: &rowID, CreatedAt: &f.now, UpdatedAt: &f.now, CampaignID: &campaignID,
			RecipientID: &recipientID, CampaignTemplateID: &templateID, Language: &code, SendAt: &f.now,
		})
	}
	return campaignID
}

// closed reports whether the campaign is set to close, as Close does
func (f *templateLanguageFixture) closed(campaignID uuid.UUID) bool {
	f.t.Helper()
	var row database.Campaign
	if err := f.db.Where("id = ?", campaignID).First(&row).Error; err != nil {
		f.t.Fatalf("load campaign: %v", err)
	}
	return row.CloseAt != nil || row.ClosedAt != nil
}

func (f *templateLanguageFixture) languageRow(templateID uuid.UUID, code string) database.CampaignTemplateLanguage {
	f.t.Helper()
	var row database.CampaignTemplateLanguage
	if err := f.db.Where("campaign_template_id = ? AND language = ?", templateID, code).First(&row).Error; err != nil {
		f.t.Fatalf("load language row: %v", err)
	}
	return row
}

func (f *templateLanguageFixture) templateIDs(templates []*model.CampaignTemplate) map[uuid.UUID]bool {
	out := map[uuid.UUID]bool{}
	for _, t := range templates {
		out[t.ID.MustGet()] = true
	}
	return out
}

// TestLookupsFindTemplatesThroughLanguageRows checks GetByEmailID and
// GetByPageID find a template that uses the content only on a language row,
// each template once, and leave other templates out
func TestLookupsFindTemplatesThroughLanguageRows(t *testing.T) {
	f := newTemplateLanguageFixture(t)
	de := f.row("de", &f.c1)
	withLanguage := f.createTemplate(f.languageTemplate(&f.c1, de))
	tmpl := f.languageTemplate(&f.c1)
	plain := f.createTemplate(tmpl)
	other := f.createTemplate(f.languageTemplate(&f.c1, f.row("fr", &f.c1)))

	byEmail, err := f.repo.GetByEmailID(f.ctx, nullablePtr(de.EmailID), &repository.CampaignTemplateOption{})
	if err != nil {
		t.Fatal(err)
	}
	if ids := f.templateIDs(byEmail); len(byEmail) != 1 || !ids[withLanguage] {
		t.Fatalf("email lookup must find only the template with the language row, got %v", ids)
	}
	byPage, err := f.repo.GetByPageID(f.ctx, nullablePtr(de.LandingPageID), &repository.CampaignTemplateOption{})
	if err != nil {
		t.Fatal(err)
	}
	if ids := f.templateIDs(byPage); len(byPage) != 1 || !ids[withLanguage] {
		t.Fatalf("page lookup must find only the template with the language row, got %v", ids)
	}
	// the template's own content is still found, and only its template
	own, err := f.repo.GetByEmailID(f.ctx, nullablePtr(tmpl.EmailID), &repository.CampaignTemplateOption{})
	if err != nil {
		t.Fatal(err)
	}
	if ids := f.templateIDs(own); len(own) != 1 || !ids[plain] || ids[other] {
		t.Fatalf("own email lookup, got %v", ids)
	}
	uses, err := f.repo.GetLanguageUsesByPageID(f.ctx, nullablePtr(de.AfterLandingPageID))
	if err != nil {
		t.Fatal(err)
	}
	if len(uses) != 1 || uses[0].TemplateID != withLanguage || uses[0].Language != "de" {
		t.Fatalf("language uses: %+v", uses)
	}
}

func nullablePtr[T any](v interface{ Get() (T, error) }) *T {
	got, err := v.Get()
	if err != nil {
		return nil
	}
	return &got
}

// TestLanguageEmailDeleteClosesCampaignsUsingIt checks a delete of an email
// that a language row uses clears the row and marks it as not usable, keeps
// the template's own email, closes the open campaigns that reach the language
// through a stamp or a route, leaves the others and program campaigns open,
// and audits the affected template languages
func TestLanguageEmailDeleteClosesCampaignsUsingIt(t *testing.T) {
	f := newTemplateLanguageFixture(t)
	logger, buf := bufferLogger(zapcore.InfoLevel)
	f.svc.AuditLogger = logger
	de := f.row("de", &f.c1)
	templateID := f.createTemplate(f.languageTemplate(&f.c1, de, f.row("fr", &f.c1)))

	stamped := f.openCampaign(templateID, "", nil, "en", "de")
	routed := f.openCampaign(templateID, "de", nil)
	englishOnly := f.openCampaign(templateID, "", nil, "en", "fr")
	programID := uuid.New()
	program := f.openCampaign(templateID, "", &programID, "de")
	sentDE := f.openCampaign(templateID, "", nil)
	f.campaignRecipientSent(sentDE, templateID, "de")

	if err := f.svc.RemoveEmailByEmailID(f.ctx, f.session, nullablePtr(de.EmailID)); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]uuid.UUID{"stamped": stamped, "routed": routed, "sent": sentDE} {
		if !f.closed(c) {
			t.Fatalf("the %s campaign must be closed", name)
		}
	}
	if f.closed(englishOnly) {
		t.Fatal("a campaign that can not reach the language must stay open")
	}
	if f.closed(program) {
		t.Fatal("a program campaign must stay open")
	}
	row := f.languageRow(templateID, "de")
	if row.EmailID != nil || row.IsUsable {
		t.Fatalf("the language row must lose the email and not be usable, got %+v", row)
	}
	if fr := f.languageRow(templateID, "fr"); fr.EmailID == nil || !fr.IsUsable {
		t.Fatal("another language row must be kept")
	}
	var tmpl database.CampaignTemplate
	if err := f.db.Where("id = ?", templateID).First(&tmpl).Error; err != nil {
		t.Fatal(err)
	}
	if tmpl.EmailID == nil {
		t.Fatal("the template keeps its own email")
	}
	events := auditLines(t, buf)
	if len(events["CampaignTemplate.RemoveEmailByEmailID"]) != 1 {
		t.Fatalf("expected one audit event, got %v", events)
	}
	details, _ := events["CampaignTemplate.RemoveEmailByEmailID"][0]["details"].(map[string]any)
	affected, _ := details["affectedTemplateLanguages"].([]any)
	if len(affected) != 1 {
		t.Fatalf("affected template languages: %v", details)
	}
	first, _ := affected[0].(map[string]any)
	if first["templateId"] != templateID.String() || first["language"] != "de" {
		t.Fatalf("affected template languages: %v", affected)
	}
	if closed := anyStrings(details["closedCampaignIds"]); len(closed) != 3 {
		t.Fatalf("closed campaigns in audit: %v", closed)
	}
}

func (f *templateLanguageFixture) campaignRecipientSent(campaignID, templateID uuid.UUID, code string) {
	f.t.Helper()
	rowID, recipientID := uuid.New(), uuid.New()
	f.create(&database.CampaignRecipient{
		ID: &rowID, CreatedAt: &f.now, UpdatedAt: &f.now, CampaignID: &campaignID,
		RecipientID: &recipientID, CampaignTemplateID: &templateID, Language: &code, SendAt: &f.now, SentAt: &f.now,
	})
}

// TestLanguagePageDeleteClearsRowAndClosesCampaigns checks a delete of a page
// that a language row uses clears that stage on the row, marks it as not
// usable and closes the campaigns that reach the language, and that a page
// the template itself loses keeps that stage on its language rows
func TestLanguagePageDeleteClearsRowAndClosesCampaigns(t *testing.T) {
	f := newTemplateLanguageFixture(t)
	de := f.row("de", &f.c1)
	tmpl := f.languageTemplate(&f.c1, de)
	templateID := f.createTemplate(tmpl)
	stamped := f.openCampaign(templateID, "", nil, "de")
	englishOnly := f.openCampaign(templateID, "", nil, "en")

	if err := f.svc.RemovePagesByPageID(f.ctx, f.session, nullablePtr(de.LandingPageID)); err != nil {
		t.Fatal(err)
	}
	if !f.closed(stamped) || f.closed(englishOnly) {
		t.Fatal("only the campaign that reaches the language must be closed")
	}
	row := f.languageRow(templateID, "de")
	if row.LandingPageID != nil || row.IsUsable || row.AfterLandingPageID == nil {
		t.Fatalf("the row must lose only the landing page and not be usable, got %+v", row)
	}

	// the template loses its own after page: only the main content is
	// missing, the language rows keep their after page
	fr := f.row("fr", &f.c1)
	tmpl2 := f.languageTemplate(&f.c1, fr)
	second := f.createTemplate(tmpl2)
	if err := f.svc.RemovePagesByPageID(f.ctx, f.session, nullablePtr(tmpl2.AfterLandingPageID)); err != nil {
		t.Fatal(err)
	}
	row = f.languageRow(second, "fr")
	if row.AfterLandingPageID == nil || *row.AfterLandingPageID != fr.AfterLandingPageID.MustGet() || !row.IsUsable {
		t.Fatalf("the row must keep its after page, got %+v", row)
	}
}

// TestContentRemovalClosesCampaignsNow checks every content removal closes the
// campaigns using the content now, also one with a later close time, leaves
// closed campaigns and program campaigns alone, and audits only the campaigns
// that were closed
func TestContentRemovalClosesCampaignsNow(t *testing.T) {
	type removal struct {
		name   string
		column string
		remove func(f *templateLanguageFixture, contentID uuid.UUID, de *model.CampaignTemplateLanguage) error
		event  string
	}
	cases := []removal{
		{"domain", "domain_id", func(f *templateLanguageFixture, id uuid.UUID, _ *model.CampaignTemplateLanguage) error {
			return f.svc.RemoveDomainByDomainID(f.ctx, f.session, &id)
		}, "CampaignTemplate.RemoveDomainByDomainID"},
		{"smtp", "smtp_configuration_id", func(f *templateLanguageFixture, id uuid.UUID, _ *model.CampaignTemplateLanguage) error {
			return f.svc.RemoveSmtpBySmtpID(f.ctx, f.session, &id)
		}, "CampaignTemplate.RemoveSmtpBySmtpID"},
		{"api sender", "api_sender_id", func(f *templateLanguageFixture, id uuid.UUID, _ *model.CampaignTemplateLanguage) error {
			return f.svc.removeAPISenderIDBySenderID(f.ctx, f.session, &id)
		}, "CampaignTemplate.RemoveAPISenderIDBySenderID"},
		{"proxy", "landing_proxy_id", func(f *templateLanguageFixture, id uuid.UUID, _ *model.CampaignTemplateLanguage) error {
			return f.svc.RemoveProxiesByProxyID(f.ctx, f.session, &id)
		}, "CampaignTemplate.RemoveProxiesByProxyID"},
		{"language email", "", func(f *templateLanguageFixture, _ uuid.UUID, de *model.CampaignTemplateLanguage) error {
			return f.svc.RemoveEmailByEmailID(f.ctx, f.session, nullablePtr(de.EmailID))
		}, "CampaignTemplate.RemoveEmailByEmailID"},
		{"language page", "", func(f *templateLanguageFixture, _ uuid.UUID, de *model.CampaignTemplateLanguage) error {
			return f.svc.RemovePagesByPageID(f.ctx, f.session, nullablePtr(de.LandingPageID))
		}, "CampaignTemplate.RemovePagesByPageID"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newTemplateLanguageFixture(t)
			logger, buf := bufferLogger(zapcore.InfoLevel)
			f.svc.AuditLogger = logger
			de := f.row("de", &f.c1)
			templateID := f.createTemplate(f.languageTemplate(&f.c1, de))
			contentID := uuid.New()
			if c.column != "" {
				if err := f.db.Model(&database.CampaignTemplate{}).Where("id = ?", templateID).Update(c.column, contentID).Error; err != nil {
					t.Fatal(err)
				}
			}
			// whole microseconds, the precision postgres stores
			later := f.now.Add(7 * 24 * time.Hour).Truncate(time.Microsecond)
			past := f.now.Add(-time.Hour).Truncate(time.Microsecond)
			withLater := f.openCampaign(templateID, "", nil, "de")
			noClose := f.openCampaign(templateID, "", nil, "de")
			alreadyClosed := f.openCampaign(templateID, "", nil, "de")
			programID := uuid.New()
			program := f.openCampaign(templateID, "", &programID, "de")
			set := func(id uuid.UUID, column string, v time.Time) {
				if err := f.db.Model(&database.Campaign{}).Where("id = ?", id).Update(column, v).Error; err != nil {
					t.Fatal(err)
				}
			}
			set(withLater, "close_at", later)
			set(alreadyClosed, "close_at", past)
			set(alreadyClosed, "closed_at", past)
			set(program, "close_at", later)

			if err := c.remove(f, contentID, de); err != nil {
				t.Fatal(err)
			}
			closeAt := func(id uuid.UUID) *time.Time {
				var row database.Campaign
				if err := f.db.Where("id = ?", id).First(&row).Error; err != nil {
					t.Fatal(err)
				}
				return row.CloseAt
			}
			soon := time.Now().UTC().Add(time.Minute)
			for name, id := range map[string]uuid.UUID{"later close time": withLater, "no close time": noClose} {
				if v := closeAt(id); v == nil || v.After(soon) {
					t.Fatalf("the campaign with %s must close now, close at %v", name, v)
				}
			}
			if v := closeAt(program); v == nil || !v.Equal(later) {
				t.Fatalf("a program campaign keeps its close time, got %v", v)
			}
			if v := closeAt(alreadyClosed); v == nil || !v.Equal(past) {
				t.Fatalf("a closed campaign is left alone, got %v", v)
			}
			events := auditLines(t, buf)
			if len(events[c.event]) != 1 {
				t.Fatalf("expected one %s audit event, got %v", c.event, events)
			}
			details, _ := events[c.event][0]["details"].(map[string]any)
			closed := map[string]bool{}
			for _, id := range anyStrings(details["closedCampaignIds"]) {
				closed[id] = true
			}
			if len(closed) != 2 || !closed[withLater.String()] || !closed[noClose.String()] {
				t.Fatalf("audit must list only the campaigns that were closed, got %v", details["closedCampaignIds"])
			}
		})
	}
}

// loaderTemplate is a template in English with an email, a before page, a
// landing page and an after proxy, and a German row
type loaderTemplate struct {
	id    uuid.UUID
	email uuid.UUID
	page  uuid.UUID
	proxy uuid.UUID
	de    *model.CampaignTemplateLanguage
}

func (f *templateLanguageFixture) loaderTemplate() loaderTemplate {
	f.t.Helper()
	lt := loaderTemplate{proxy: f.proxy()}
	tmpl := f.languageTemplate(&f.c1)
	tmpl.BeforeLandingPageID = nullable.NewNullableWithValue(f.page(&f.c1))
	tmpl.AfterLandingPageID = nullable.Nullable[uuid.UUID]{}
	tmpl.AfterLandingProxyID = nullable.NewNullableWithValue(lt.proxy)
	lt.email = tmpl.EmailID.MustGet()
	lt.page = tmpl.LandingPageID.MustGet()
	lt.de = &model.CampaignTemplateLanguage{
		Language:            "de",
		EmailID:             nullable.NewNullableWithValue(f.email(&f.c1, "hallo", "betreff")),
		BeforeLandingPageID: nullable.NewNullableWithValue(f.page(&f.c1)),
		LandingPageID:       nullable.NewNullableWithValue(f.page(&f.c1)),
	}
	tmpl.Languages = nullable.NewNullableWithValue([]*model.CampaignTemplateLanguage{lt.de})
	lt.id = f.createTemplate(tmpl)
	return lt
}

// the option sets of the load paths that must use the loader: sending, the
// copied email body and preview, the lure and phishing pages, and the deny page
var loaderPaths = map[string]*repository.CampaignTemplateOption{
	"send": {
		WithDomain: true, WithEmail: true, WithSMTPConfiguration: true, WithAPISender: true, WithIdentifier: true,
	},
	"email body": {WithEmail: true, WithDomain: true, WithIdentifier: true},
	"page": {
		WithDomain: true, WithBeforeLandingPage: true, WithLandingPage: true, WithAfterLandingPage: true,
		WithBeforeLandingProxy: true, WithLandingProxy: true, WithAfterLandingProxy: true, WithIdentifier: true,
	},
	"deny":     {WithEmail: true, WithDomain: true},
	"ids only": {},
}

// TestLanguageLoaderSwapsContent checks the loader puts the email and page ids
// and the loaded email and pages of the stamped language in place, keeps the
// proxy stages, and gives the template's own content for its language or no
// language
func TestLanguageLoaderSwapsContent(t *testing.T) {
	f := newTemplateLanguageFixture(t)
	lt := f.loaderTemplate()
	deEmail := lt.de.EmailID.MustGet()
	deBefore := lt.de.BeforeLandingPageID.MustGet()
	dePage := lt.de.LandingPageID.MustGet()
	for name, opts := range loaderPaths {
		got, err := f.repo.GetByIDForLanguage(f.ctx, &lt.id, "de", opts)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.EmailID.MustGet() != deEmail || got.LandingPageID.MustGet() != dePage || got.BeforeLandingPageID.MustGet() != deBefore {
			t.Errorf("%s: ids not swapped", name)
		}
		if got.AfterLandingProxyID.MustGet() != lt.proxy {
			t.Errorf("%s: proxy stage changed", name)
		}
		if opts.WithEmail && (got.Email == nil || got.Email.ID.MustGet() != deEmail) {
			t.Errorf("%s: loaded email not swapped", name)
		}
		if !opts.WithEmail && got.Email != nil {
			t.Errorf("%s: email loaded without the option", name)
		}
		if opts.WithLandingPage && (got.LandingPage == nil || got.LandingPage.ID.MustGet() != dePage) {
			t.Errorf("%s: loaded landing page not swapped", name)
		}
		if opts.WithBeforeLandingPage && (got.BeforeLandingePage == nil || got.BeforeLandingePage.ID.MustGet() != deBefore) {
			t.Errorf("%s: loaded before page not swapped", name)
		}
		if opts.WithAfterLandingProxy && (got.AfterLandingProxy == nil || got.AfterLandingProxy.ID.MustGet() != lt.proxy) {
			t.Errorf("%s: after proxy not loaded", name)
		}
		if got.AfterLandingPageID.IsSpecified() && !got.AfterLandingPageID.IsNull() {
			t.Errorf("%s: after page set on a proxy stage", name)
		}
		// the template language and no language give the template's own content
		for _, code := range []string{"en", ""} {
			own, err := f.repo.GetByIDForLanguage(f.ctx, &lt.id, code, opts)
			if err != nil {
				t.Fatalf("%s %q: %v", name, code, err)
			}
			if own.EmailID.MustGet() != lt.email || own.LandingPageID.MustGet() != lt.page {
				t.Errorf("%s %q: not the template content", name, code)
			}
			if opts.WithEmail && own.Email.ID.MustGet() != lt.email {
				t.Errorf("%s %q: loaded email is not the template email", name, code)
			}
		}
	}
}

// TestLanguageLoaderMissingLanguage checks a language the template does not
// have, or has on another template only, returns the typed error and never
// the default content
func TestLanguageLoaderMissingLanguage(t *testing.T) {
	f := newTemplateLanguageFixture(t)
	lt := f.loaderTemplate()
	// another template has French, this one does not
	f.createTemplate(f.languageTemplate(&f.c1, f.row("fr", &f.c1)))
	for _, code := range []string{"fr", "xx"} {
		got, err := f.repo.GetByIDForLanguage(f.ctx, &lt.id, code, &repository.CampaignTemplateOption{WithEmail: true})
		if !errors.Is(err, repository.ErrTemplateLanguageUnavailable) {
			t.Fatalf("%s: want ErrTemplateLanguageUnavailable, got %v", code, err)
		}
		if got != nil {
			t.Fatalf("%s: content returned with the error", code)
		}
	}
	// a template that is gone is not found, as with GetByID
	missing := uuid.New()
	if _, err := f.repo.GetByIDForLanguage(f.ctx, &missing, "de", nil); err == nil || errors.Is(err, repository.ErrTemplateLanguageUnavailable) {
		t.Fatalf("missing template: %v", err)
	}
}

// TestLeftoverRowPageDeleteKeepsRowUsable checks that deleting a row page of
// a stage the template no longer has as a page, after its main page was
// deleted, keeps the row usable and its campaigns open
func TestLeftoverRowPageDeleteKeepsRowUsable(t *testing.T) {
	f := newTemplateLanguageFixture(t)
	de := f.row("de", &f.c1)
	id := f.createTemplate(f.languageTemplate(&f.c1, de))
	stored := f.storedTemplate(id)
	campaign := f.openCampaign(id, "", nil, "de")

	if err := f.repo.RemovePageIDFromAll(f.ctx, nullablePtr[uuid.UUID](stored.AfterLandingPageID)); err != nil {
		t.Fatal(err)
	}
	// the German after page is not served any more
	if err := f.svc.RemovePagesByPageID(f.ctx, f.session, nullablePtr[uuid.UUID](de.AfterLandingPageID)); err != nil {
		t.Fatalf("remove German after page: %v", err)
	}
	row := f.languageRow(id, "de")
	if row.AfterLandingPageID != nil || !row.IsUsable {
		t.Fatalf("want the page cleared and the row usable, got %+v", row)
	}
	if f.closed(campaign) {
		t.Fatal("the campaign was closed")
	}
	// the German landing page is still a stage of the template
	if err := f.svc.RemovePagesByPageID(f.ctx, f.session, nullablePtr[uuid.UUID](de.LandingPageID)); err != nil {
		t.Fatalf("remove German landing page: %v", err)
	}
	if row := f.languageRow(id, "de"); row.IsUsable {
		t.Fatal("a row without its landing page is usable")
	}
	if !f.closed(campaign) {
		t.Fatal("the campaign using German was not closed")
	}
}

// TestTemplatePageDeleteKeepsLanguagePages checks that deleting the
// template's own page keeps that stage on its language rows, so a new main
// page can be set without sending the languages again. An update that turns
// the stage into a proxy still clears it on the rows.
func TestTemplatePageDeleteKeepsLanguagePages(t *testing.T) {
	f := newTemplateLanguageFixture(t)
	de := f.row("de", &f.c1)
	id := f.createTemplate(f.languageTemplate(&f.c1, de))
	stored := f.storedTemplate(id)

	if err := f.repo.RemovePageIDFromAll(f.ctx, nullablePtr[uuid.UUID](stored.LandingPageID)); err != nil {
		t.Fatal(err)
	}
	if err := f.repo.RemovePageIDFromAll(f.ctx, nullablePtr[uuid.UUID](stored.AfterLandingPageID)); err != nil {
		t.Fatal(err)
	}
	row := f.languageRow(id, "de")
	if row.LandingPageID == nil || *row.LandingPageID != de.LandingPageID.MustGet() ||
		row.AfterLandingPageID == nil || *row.AfterLandingPageID != de.AfterLandingPageID.MustGet() {
		t.Fatalf("the language row lost its pages: %+v", row)
	}
	if !row.IsUsable {
		t.Fatal("the language row is not usable")
	}
	// a new main landing page without the languages
	if err := f.svc.UpdateByID(f.ctx, f.session, &id, &model.CampaignTemplate{
		LandingPageID: nullable.NewNullableWithValue(f.page(&f.c1)),
	}); err != nil {
		t.Fatalf("new main landing page: %v", err)
	}
	row = f.languageRow(id, "de")
	if row.LandingPageID == nil || row.AfterLandingPageID == nil || !row.IsUsable {
		t.Fatalf("the language row lost its pages on update: %+v", row)
	}
	// the after stage, empty since its page was deleted, becomes a proxy
	if err := f.svc.UpdateByID(f.ctx, f.session, &id, &model.CampaignTemplate{
		AfterLandingProxyID: nullable.NewNullableWithValue(f.proxy()),
	}); err != nil {
		t.Fatalf("after stage to proxy: %v", err)
	}
	row = f.languageRow(id, "de")
	if row.AfterLandingPageID != nil || row.LandingPageID == nil {
		t.Fatalf("proxy stage: want only the after page cleared, got %+v", row)
	}
}
